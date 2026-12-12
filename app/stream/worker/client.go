package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"td-alerts/app/platform/secret"
	"td-alerts/app/stream/domain"
)

// limitText marks a rejection by the 500-symbol limit, which is temporary.
const limitText = "no credits are left"

// Metrics is the subset of app/platform/metrics the client reports to.
type Metrics interface {
	Reconnected()
	PendingSymbols(n int)
}

// stopGrace bounds the wait for the reader goroutine once a session is over.
const stopGrace = 2 * time.Second

// Deps are the optional collaborators; the zero value works.
type Deps struct {
	// OnUnsubscribed gets the symbols whose subscription ended: from the reader
	// goroutine, in order with the ticks, when the server confirms an unsubscribe,
	// and when a connection ends, after the reader has stopped, with the symbols it
	// carried that are no longer wanted (their unsubscribe was in flight). A drop or
	// a shutdown does not report wanted symbols. The previous tick of each reported
	// symbol is stale from then on.
	OnUnsubscribed func(symbols []string)
	// OnSubscribed gets the symbols the server confirmed a subscription of, from
	// the reader goroutine, before any of their ticks on that subscription: on
	// every connection, and when a symbol gets a slot back. There may be a gap
	// since their previous tick.
	OnSubscribed func(symbols []string)
	Now          func() time.Time // [time.Now]
	Log          *slog.Logger     // [slog.Default()]
	Metrics      Metrics          // [none]
}

// Client keeps one connection to the price stream and a desired set of symbols.
type Client struct {
	cfg     Config
	apiKey  secret.Secret
	onTick  func(ctx context.Context, t domain.Tick)
	onUnsub func([]string)
	onSub   func([]string)
	now     func() time.Time
	log     *slog.Logger
	met     Metrics

	mu     sync.Mutex
	wanted map[string]int // symbol -> rule count
	ranked []string       // wanted symbols in slot order
	conn   *connState     // nil while disconnected
}

// connState is what is known of the current connection; it is dropped with it.
type connState struct {
	subscribed map[string]bool
	subSent    map[string]time.Time
	unsubSent  map[string]time.Time
	limited    map[string]time.Time // symbol -> not before
	unknown    map[string]bool
}

// New builds a client. onTick runs on the reader goroutine with the session
// context and must return promptly when that context is done; a slow onTick
// stalls the feed.
func New(cfg Config, apiKey secret.Secret, onTick func(ctx context.Context, t domain.Tick), deps Deps) *Client {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	return &Client{
		cfg: cfg, apiKey: apiKey, onTick: onTick, onUnsub: deps.OnUnsubscribed, onSub: deps.OnSubscribed, now: deps.Now, log: deps.Log.With("component", "stream-ws"), met: deps.Metrics,
		wanted: map[string]int{},
	}
}

// Want replaces the desired set: symbol -> number of rules that need it.
// Symbols with a slash (forex, crypto) get slots first, then the larger rule
// counts, then alphabetical order. Only MaxSymbols symbols can be subscribed;
// the rest stay pending.
func (c *Client) Want(symbols map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wanted = make(map[string]int, len(symbols))
	c.ranked = c.ranked[:0]
	for s, n := range symbols {
		c.wanted[s] = n
		c.ranked = append(c.ranked, s)
	}
	sort.Slice(c.ranked, func(i, j int) bool {
		a, b := c.ranked[i], c.ranked[j]
		if sa, sb := strings.Contains(a, "/"), strings.Contains(b, "/"); sa != sb {
			return sa
		}
		if c.wanted[a] != c.wanted[b] {
			return c.wanted[a] > c.wanted[b]
		}
		return a < b
	})
}

// Pending is the number of wanted symbols that are not subscribed now: waiting
// for a slot or in flight, or all of them while offline. Symbols the server
// does not know are not pending; see Unknown.
func (c *Client) Pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pendingLocked()
}

func (c *Client) pendingLocked() int {
	n := 0
	for s := range c.wanted {
		if c.conn == nil || (!c.conn.subscribed[s] && !c.conn.unknown[s]) {
			n++
		}
	}
	return n
}

// Connected reports whether a connection to the server is open now.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// Unknown lists the wanted symbols the server rejected as unknown on this connection.
func (c *Client) Unknown() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if c.conn != nil {
		for s := range c.conn.unknown {
			if _, ok := c.wanted[s]; ok {
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Subscribed lists the symbols the server confirmed on the current connection.
func (c *Client) Subscribed() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	if c.conn != nil {
		for s := range c.conn.subscribed {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// Run connects and keeps the connection until ctx ends; it then returns ctx.Err().
func (c *Client) Run(ctx context.Context) error {
	backoff := c.cfg.BackoffMin
	first := true
	for ctx.Err() == nil {
		healthy, err := c.session(ctx, !first)
		first = false
		if ctx.Err() != nil {
			break
		}
		if healthy {
			backoff = c.cfg.BackoffMin
		}
		c.log.Warn("stream connection lost", "err", c.redact(err), "retry_in", backoff)
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, c.cfg.BackoffMax)
	}
	return ctx.Err()
}

// redact keeps the API key out of logs and errors.
func (c *Client) redact(err error) error {
	key := c.apiKey.Reveal()
	if err == nil || key == "" {
		return err
	}
	msg := strings.ReplaceAll(err.Error(), url.QueryEscape(key), "***")
	return errors.New(strings.ReplaceAll(msg, key, "***"))
}

func (c *Client) dialURL() (string, error) {
	u, err := url.Parse(c.cfg.URL)
	if err != nil {
		return "", errors.New("invalid stream URL")
	}
	q := u.Query()
	q.Set("apikey", c.apiKey.Reveal())
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// session runs one connection; healthy tells whether the server ever spoke.
func (c *Client) session(ctx context.Context, reconnect bool) (healthy bool, err error) {
	target, err := c.dialURL()
	if err != nil {
		return false, err
	}
	dctx, dcancel := context.WithTimeout(ctx, 10*time.Second)
	ws, _, err := websocket.Dial(dctx, target, nil)
	dcancel()
	if err != nil {
		return false, err
	}
	ws.SetReadLimit(1 << 22)
	defer func() { _ = ws.CloseNow() }()

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()

	c.mu.Lock()
	c.conn = &connState{
		subscribed: map[string]bool{}, subSent: map[string]time.Time{}, unsubSent: map[string]time.Time{},
		limited: map[string]time.Time{}, unknown: map[string]bool{},
	}
	c.mu.Unlock()
	readerDone := false
	defer func() {
		c.mu.Lock()
		var lost []string
		if c.conn != nil {
			for s := range c.conn.subscribed {
				// A wanted symbol is subscribed again on the next connection and
				// keeps its previous tick (warm-up covers the gap); only a symbol
				// whose unsubscribe was still in flight is reported.
				if _, wanted := c.wanted[s]; !wanted {
					lost = append(lost, s)
				}
			}
		}
		c.conn = nil
		c.mu.Unlock()
		c.reportPending()
		if readerDone && len(lost) > 0 && c.onUnsub != nil {
			sort.Strings(lost)
			c.onUnsub(lost)
		}
	}()
	if reconnect && c.met != nil {
		c.met.Reconnected()
	}
	c.log.Info("stream connected", "reconnect", reconnect)

	type readResult struct {
		healthy bool
		err     error
	}
	done := make(chan readResult, 1)
	go func() {
		h, err := c.readLoop(sctx, ws)
		done <- readResult{h, err}
	}()

	hb := time.NewTicker(c.cfg.Heartbeat)
	defer hb.Stop()
	rec := time.NewTicker(c.cfg.ReconcileEvery)
	defer rec.Stop()
	for {
		select {
		case r := <-done:
			readerDone = true
			return r.healthy, r.err
		case <-sctx.Done():
			r, ok := stop(cancel, done)
			readerDone = ok
			return r.healthy, sctx.Err()
		case <-hb.C:
			err = c.write(sctx, ws, map[string]any{"action": "heartbeat"})
		case <-rec.C:
			err = c.reconcile(sctx, ws)
			c.reportPending()
		}
		if err != nil {
			r, ok := stop(cancel, done)
			readerDone = ok
			return r.healthy, err
		}
	}
}

// stop cancels the session and waits for the reader, but not longer than stopGrace.
func stop[T any](cancel context.CancelFunc, done <-chan T) (r T, ok bool) {
	cancel()
	select {
	case r = <-done:
		return r, true
	case <-time.After(stopGrace):
		return r, false
	}
}

func (c *Client) reportPending() {
	if c.met != nil {
		c.met.PendingSymbols(c.Pending())
	}
}

func (c *Client) write(ctx context.Context, ws *websocket.Conn, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return ws.Write(wctx, websocket.MessageText, b)
}

// reconcile sends at most one subscribe or unsubscribe message: first the
// symbols that must free slots or are no longer wanted, otherwise the missing ones.
func (c *Client) reconcile(ctx context.Context, ws *websocket.Conn) error {
	action, symbols := c.plan()
	if len(symbols) == 0 {
		return nil
	}
	return c.write(ctx, ws, map[string]any{
		"action": action,
		"params": map[string]string{"symbols": strings.Join(symbols, ",")},
	})
}

// plan picks the next message and records it as sent. A request whose status
// does not arrive within LimitRetry counts as lost and is sent again.
func (c *Client) plan() (action string, symbols []string) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.conn
	if st == nil {
		return "", nil
	}
	for _, m := range []map[string]time.Time{st.subSent, st.unsubSent} {
		for s, at := range m {
			if now.Sub(at) > c.cfg.LimitRetry {
				delete(m, s)
			}
		}
	}
	target := make(map[string]bool, c.cfg.MaxSymbols)
	var order []string
	for _, s := range c.ranked {
		if len(order) == c.cfg.MaxSymbols {
			break
		}
		if !st.unknown[s] {
			target[s] = true
			order = append(order, s)
		}
	}
	// Everything the server has, or is about to have, that is out of the target goes first.
	have := map[string]bool{}
	for s := range st.subscribed {
		have[s] = true
	}
	for s := range st.subSent {
		have[s] = true
	}
	for s := range have {
		if !target[s] && st.unsubSent[s].IsZero() {
			symbols = append(symbols, s)
		}
	}
	if len(symbols) > 0 {
		sort.Strings(symbols)
		for _, s := range symbols {
			st.unsubSent[s] = now
		}
		return "unsubscribe", symbols
	}
	for _, s := range order {
		if have[s] || !st.unsubSent[s].IsZero() {
			continue
		}
		if at, ok := st.limited[s]; ok && now.Before(at) {
			continue
		}
		symbols = append(symbols, s)
	}
	for _, s := range symbols {
		st.subSent[s] = now
	}
	return "subscribe", symbols
}

type symbolInfo struct {
	Symbol  string `json:"symbol"`
	Message string `json:"message"`
}

type message struct {
	Event     string       `json:"event"`
	Status    string       `json:"status"`
	Symbol    string       `json:"symbol"`
	Price     float64      `json:"price"`
	Timestamp int64        `json:"timestamp"`
	Success   []symbolInfo `json:"success"`
	Fails     []symbolInfo `json:"fails"`
	Message   string       `json:"message"`
}

// readLoop reads until the connection fails or stays silent for cfg.Silence.
func (c *Client) readLoop(ctx context.Context, ws *websocket.Conn) (healthy bool, err error) {
	for {
		rctx, cancel := context.WithTimeout(ctx, c.cfg.Silence)
		_, data, err := ws.Read(rctx)
		silent := rctx.Err() != nil && ctx.Err() == nil
		cancel()
		if err != nil {
			if silent {
				return healthy, fmt.Errorf("no message for %s", c.cfg.Silence)
			}
			return healthy, err
		}
		healthy = true
		var m message
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		c.handle(ctx, m)
	}
}

func (c *Client) handle(ctx context.Context, m message) {
	switch m.Event {
	case "price":
		if m.Symbol == "" {
			return
		}
		c.mu.Lock()
		_, wanted := c.wanted[m.Symbol]
		c.mu.Unlock()
		if !wanted {
			return
		}
		c.onTick(ctx, domain.Tick{Symbol: m.Symbol, Price: m.Price, TS: time.Unix(m.Timestamp, 0).UTC(), ReceivedAt: c.now()})
	case "subscribe-status":
		var added []string
		defer func() {
			if len(added) > 0 && c.onSub != nil {
				c.onSub(added)
			}
		}()
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.conn
		if st == nil {
			return
		}
		for _, s := range m.Success {
			delete(st.subSent, s.Symbol)
			delete(st.limited, s.Symbol)
			if !st.subscribed[s.Symbol] {
				added = append(added, s.Symbol)
			}
			st.subscribed[s.Symbol] = true
		}
		for _, s := range m.Fails {
			delete(st.subSent, s.Symbol)
			delete(st.subscribed, s.Symbol)
			if strings.Contains(s.Message, limitText) {
				st.limited[s.Symbol] = c.now().Add(c.cfg.LimitRetry)
				c.log.Debug("symbol rejected by the limit", "symbol", s.Symbol)
			} else {
				st.unknown[s.Symbol] = true
				c.log.Warn("unknown symbol", "symbol", s.Symbol)
			}
		}
	case "unsubscribe-status":
		var gone []string
		c.mu.Lock()
		if st := c.conn; st != nil {
			for _, s := range append(m.Success, m.Fails...) {
				delete(st.unsubSent, s.Symbol)
				if st.subscribed[s.Symbol] {
					delete(st.subscribed, s.Symbol)
					gone = append(gone, s.Symbol)
				}
			}
		}
		c.mu.Unlock()
		if len(gone) > 0 && c.onUnsub != nil {
			c.onUnsub(gone)
		}
	case "error":
		// Our own pacing keeps us below the server limit; if it still answers
		// with an error, forget what was in flight so the next tick resends it.
		c.log.Warn("stream error", "message", m.Message)
		c.mu.Lock()
		if st := c.conn; st != nil {
			clear(st.subSent)
			clear(st.unsubSent)
		}
		c.mu.Unlock()
	}
}
