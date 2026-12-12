package tdstub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Paths the WebSocket half serves.
const (
	WSPath      = "/v1/quotes/price"
	WSFaultPath = "/_stub/ws/fault"
)

const wsLimitMessage = "Unfortunately, no credits are left to subscribe to any new symbols. " +
	"Consider unsubscribing from some instruments or upgrading to an upper-tier plan at https://twelvedata.com/pricing"

// WSConfig configures a WSServer; zero values take the defaults in brackets.
type WSConfig struct {
	Source       *WSSource
	Shift        time.Duration    // whole hours between the wall clock and the recording; the REST half's value (see ComputeShift)
	Now          func() time.Time // [time.Now]
	KeyLimit     int              // symbols per API key over all connections [500]
	ReleaseDelay time.Duration    // how long a dropped connection keeps its symbols [10s]
	EventLimit   int              // subscribe/unsubscribe/reset events per minute per connection [100]
	TickMin      time.Duration    // per-symbol gap between ticks, lower bound [1s]
	TickMax      time.Duration    // per-symbol gap between ticks, upper bound [2s]
	MaxLate      time.Duration    // largest delay of a new minute for forex and stocks; digital gets a quarter [4s]
}

func (c *WSConfig) defaults() {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.KeyLimit == 0 {
		c.KeyLimit = 500
	}
	if c.ReleaseDelay == 0 {
		c.ReleaseDelay = 10 * time.Second
	}
	if c.EventLimit == 0 {
		c.EventLimit = 100
	}
	if c.TickMin == 0 {
		c.TickMin = time.Second
	}
	if c.TickMax < c.TickMin {
		c.TickMax = 2 * c.TickMin
	}
	if c.MaxLate == 0 {
		c.MaxLate = 4 * time.Second
	}
}

// WSServer is the WebSocket half of the Twelve Data stub.
type WSServer struct {
	cfg   WSConfig
	shift time.Duration
	insts map[string]*wsInstrument

	mu          sync.Mutex
	used        map[string]int // API key -> subscribed symbols over all connections
	conns       map[*wsConn]struct{}
	silentUntil time.Time
}

// NewWSServer builds the server. Recorded timestamps move forward by cfg.Shift, the same
// shift the REST half applies (ComputeShift picks it once per stub process).
func NewWSServer(cfg WSConfig) (*WSServer, error) {
	cfg.defaults()
	if cfg.Source == nil || len(cfg.Source.Series) == 0 {
		return nil, errors.New("tdstub: websocket source has no series")
	}
	for _, s := range cfg.Source.Series {
		if len(s.Bars) == 0 {
			return nil, errors.New("tdstub: websocket source has an empty series")
		}
	}
	if cfg.Shift < 0 || cfg.Shift%time.Hour != 0 {
		return nil, fmt.Errorf("tdstub: shift %s is not a non-negative whole number of hours", cfg.Shift)
	}
	return &WSServer{
		cfg:   cfg,
		shift: cfg.Shift,
		insts: resolveWSInstruments(cfg.Source),
		used:  map[string]int{},
		conns: map[*wsConn]struct{}{},
	}, nil
}

// Handler mounts both endpoints: WSPath (the stream) and WSFaultPath (fault control).
func (s *WSServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(WSPath, s.ServeWS)
	mux.HandleFunc(WSFaultPath, s.ServeFault)
	return mux
}

// WSFault is the body of POST /_stub/ws/fault.
type WSFault struct {
	Drop          bool     `json:"drop"`           // drop every open connection
	SilentSeconds *float64 `json:"silent_seconds"` // send nothing at all for this long; 0 ends a silence, absent leaves it
}

// ServeFault applies a WSFault.
func (s *WSServer) ServeFault(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var f WSFault
	if err := json.NewDecoder(r.Body).Decode(&f); err != nil || (f.SilentSeconds != nil && *f.SilentSeconds < 0) {
		http.Error(w, `body must be {"drop":bool,"silent_seconds":number>=0}`, http.StatusBadRequest)
		return
	}
	silent := 0.0
	if f.SilentSeconds != nil {
		silent = *f.SilentSeconds
		s.mu.Lock()
		s.silentUntil = time.Time{}
		if silent > 0 {
			s.silentUntil = s.cfg.Now().Add(time.Duration(silent * float64(time.Second)))
		}
		s.mu.Unlock()
	}
	dropped := 0
	if f.Drop {
		dropped = s.DropAll()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"dropped": dropped, "silent_seconds": silent})
}

// DropAll closes every open connection abruptly and returns how many there were.
// Their symbols are released after the release delay, as for any dropped connection.
func (s *WSServer) DropAll() int {
	s.mu.Lock()
	conns := make([]*wsConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.ws.CloseNow()
	}
	return len(conns)
}

func (s *WSServer) silent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Now().Before(s.silentUntil)
}

func (s *WSServer) acquire(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used[key] >= s.cfg.KeyLimit {
		return false
	}
	s.used[key]++
	return true
}

func (s *WSServer) release(key string, n int) {
	if n == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used[key] -= n; s.used[key] <= 0 {
		delete(s.used, key)
	}
}

type wsSub struct {
	inst *wsInstrument
	next time.Time
	n    int64
	// closeAt, when set, is the minute boundary at which the closing tick of the minute before it is due.
	closeAt time.Time
}

type wsConn struct {
	s   *WSServer
	key string
	ws  *websocket.Conn

	mu     sync.Mutex
	subs   map[string]*wsSub
	events []time.Time
}

// ServeWS serves one stream connection; the API key comes from ?apikey=.
func (s *WSServer) ServeWS(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("apikey")
	if key == "" {
		http.Error(w, `{"code":401,"message":"apikey is missing","status":"error"}`, http.StatusUnauthorized)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(1 << 20)
	c := &wsConn{s: s, key: key, ws: ws, subs: map[string]*wsSub{}}
	s.mu.Lock()
	s.conns[c] = struct{}{}
	s.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	go c.push(ctx)
	c.read(ctx)
	cancel()
	_ = ws.CloseNow()

	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	c.mu.Lock()
	n := len(c.subs)
	c.subs = map[string]*wsSub{}
	c.mu.Unlock()
	// Symbols of a dropped connection stay charged for a while, as measured.
	// The delay runs on the real clock, not on cfg.Now.
	time.AfterFunc(s.cfg.ReleaseDelay, func() { s.release(c.key, n) })
}

// send writes one message; while a silence fault is active it writes nothing at all.
func (c *wsConn) send(ctx context.Context, v any) error {
	if c.s.silent() {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.ws.Write(ctx, websocket.MessageText, b)
}

type wsSymbolInfo struct {
	Symbol   string `json:"symbol"`
	Exchange string `json:"exchange,omitempty"`
	Type     string `json:"type,omitempty"`
	Message  string `json:"message,omitempty"`
}

type wsStatus struct {
	Event   string         `json:"event"`
	Status  string         `json:"status"`
	Success []wsSymbolInfo `json:"success"`
	Fails   []wsSymbolInfo `json:"fails"`
	Message string         `json:"message,omitempty"`
}

type wsPrice struct {
	Event         string  `json:"event"`
	Symbol        string  `json:"symbol"`
	CurrencyBase  string  `json:"currency_base"`
	CurrencyQuote string  `json:"currency_quote"`
	Exchange      string  `json:"exchange,omitempty"`
	Type          string  `json:"type"`
	Timestamp     int64   `json:"timestamp"`
	Price         float64 `json:"price"`
}

func (c *wsConn) read(ctx context.Context) {
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			Action string `json:"action"`
			Params struct {
				Symbols json.RawMessage `json:"symbols"`
			} `json:"params"`
		}
		if json.Unmarshal(data, &req) != nil {
			continue
		}
		var reply any
		switch req.Action {
		case "subscribe", "unsubscribe", "reset":
			if !c.allow() {
				reply = wsStatus{Event: "error", Status: "error", Message: "Too many requests: at most 100 subscribe, unsubscribe and reset events per minute per connection"}
				break
			}
			switch req.Action {
			case "subscribe":
				reply = c.subscribe(parseWSSymbols(req.Params.Symbols))
			case "unsubscribe":
				reply = c.unsubscribe(parseWSSymbols(req.Params.Symbols))
			default:
				c.reset()
				reply = map[string]string{"event": "reset", "status": "ok"}
			}
		case "heartbeat":
			reply = map[string]string{"event": "heartbeat", "status": "ok"}
		default: // anything unknown: no reply
			continue
		}
		if c.send(ctx, reply) != nil {
			return
		}
	}
}

// allow counts one event against the per-minute limit of the connection.
func (c *wsConn) allow() bool {
	now := c.s.cfg.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := c.events[:0]
	for _, t := range c.events {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	c.events = kept
	if len(c.events) >= c.s.cfg.EventLimit {
		return false
	}
	c.events = append(c.events, now)
	return true
}

// parseWSSymbols accepts "A,B" (as recorded) or ["A","B"].
func parseWSSymbols(raw json.RawMessage) []string {
	var list []string
	var str string
	if json.Unmarshal(raw, &str) == nil {
		list = strings.Split(str, ",")
	} else if json.Unmarshal(raw, &list) != nil {
		return nil
	}
	seen := map[string]bool{}
	out := list[:0]
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func infoOf(in *wsInstrument) wsSymbolInfo {
	return wsSymbolInfo{Symbol: in.Symbol, Exchange: in.Exchange, Type: in.Type}
}

func (c *wsConn) subscribe(symbols []string) wsStatus {
	st := wsStatus{Event: "subscribe-status", Status: "ok"}
	now := c.s.cfg.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, sym := range symbols {
		in, known := c.s.insts[sym]
		switch {
		case !known:
			st.Fails = append(st.Fails, wsSymbolInfo{Symbol: sym})
		case c.subs[sym] != nil:
			st.Success = append(st.Success, infoOf(in))
		case !c.s.acquire(c.key):
			fail := infoOf(in)
			fail.Message = wsLimitMessage
			st.Fails = append(st.Fails, fail)
		default:
			c.subs[sym] = &wsSub{inst: in, next: now.Add(c.gap(sym, 0) / 2)}
			st.Success = append(st.Success, infoOf(in))
		}
	}
	if len(st.Fails) > 0 {
		st.Status = "warning"
	}
	return st
}

// gap is the deterministic pause before tick n of a symbol, within [TickMin, TickMax].
func (c *wsConn) gap(sym string, n int64) time.Duration {
	span := int64(c.s.cfg.TickMax - c.s.cfg.TickMin)
	if span <= 0 {
		return c.s.cfg.TickMin
	}
	return c.s.cfg.TickMin + time.Duration(int64(wsHash(sym, n+1000)%uint64(span)))
}

func (c *wsConn) unsubscribe(symbols []string) wsStatus {
	st := wsStatus{Event: "unsubscribe-status", Status: "ok"}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, sym := range symbols {
		if sub := c.subs[sym]; sub != nil {
			delete(c.subs, sym)
			c.s.release(c.key, 1)
			st.Success = append(st.Success, infoOf(sub.inst))
		} else {
			st.Fails = append(st.Fails, wsSymbolInfo{Symbol: sym})
		}
	}
	if len(st.Fails) > 0 {
		st.Status = "warning"
	}
	return st
}

func (c *wsConn) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.s.release(c.key, len(c.subs))
	c.subs = map[string]*wsSub{}
}

// push sends the price ticks of every subscribed symbol.
func (c *wsConn) push(ctx context.Context) {
	res := min(max(c.s.cfg.TickMin/4, 5*time.Millisecond), 100*time.Millisecond)
	tick := time.NewTicker(res)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			for _, p := range c.due() {
				if c.send(ctx, p) != nil {
					return
				}
			}
		}
	}
}

// due returns the ticks whose time has come and schedules the next ones.
func (c *wsConn) due() []wsPrice {
	now := c.s.cfg.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []wsPrice
	for sym, sub := range c.subs {
		if now.Before(sub.next) {
			continue
		}
		sub.n++
		var ts int64
		var price float64
		if !sub.closeAt.IsZero() {
			// The closing tick of the minute that just ended carries its close exactly.
			ts, price = closeTick(sub.inst, sub.closeAt.Add(-time.Minute), c.s.shift)
			sub.closeAt = time.Time{}
			sub.next = now.Add(c.gap(sym, sub.n))
		} else {
			ts, price = tickAt(sub.inst, now, c.s.shift, c.s.cfg.MaxLate)
			sub.next = now.Add(c.gap(sym, sub.n))
			// A tick due after the minute turns is replaced by a closing tick at the turn.
			if b := now.Truncate(time.Minute).Add(time.Minute); sub.next.After(b) {
				sub.next, sub.closeAt = b, b
			}
		}
		p := wsPrice{
			Event: "price", Symbol: sym, CurrencyBase: sub.inst.CurrencyBase, CurrencyQuote: sub.inst.CurrencyQuote,
			Type: typeDisplay(sub.inst.Type), Timestamp: ts, Price: price,
		}
		if sub.inst.Type != "PHYSICAL_CURRENCY" {
			p.Exchange = sub.inst.Exchange
		}
		out = append(out, p)
	}
	return out
}
