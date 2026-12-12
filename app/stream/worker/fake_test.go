package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"td-alerts/app/platform/secret"
	"td-alerts/app/stream/domain"
)

const fakeLimitText = "Unfortunately, no credits are left to subscribe to any new symbols."

type tickT = domain.Tick

type request struct {
	Conn    int
	At      time.Time
	Action  string
	Symbols []string
}

// fakeServer is a minimal Twelve Data stream: it knows a set of symbols, enforces a
// symbol limit over all connections and records every request.
type fakeServer struct {
	t     *testing.T
	ts    *httptest.Server
	limit int
	known func(string) bool

	mu      sync.Mutex
	reqs    []request
	conns   []*websocket.Conn
	used    map[string]bool // symbols charged, over all connections
	mute    bool            // answer nothing at all
	badKeys int
}

func newFake(t *testing.T, limit int, known func(string) bool) *fakeServer {
	t.Helper()
	f := &fakeServer{t: t, limit: limit, known: known, used: map[string]bool{}}
	f.ts = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.ts.Close)
	return f
}

func (f *fakeServer) url() string { return "ws" + strings.TrimPrefix(f.ts.URL, "http") }

func (f *fakeServer) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("apikey") != "key" {
		f.mu.Lock()
		f.badKeys++
		f.mu.Unlock()
		http.Error(w, "no key", http.StatusUnauthorized)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(1 << 22)
	f.mu.Lock()
	id := len(f.conns)
	f.conns = append(f.conns, ws)
	f.mu.Unlock()
	ctx := r.Context()
	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var req struct {
			Action string `json:"action"`
			Params struct {
				Symbols string `json:"symbols"`
			} `json:"params"`
		}
		if json.Unmarshal(data, &req) != nil {
			continue
		}
		var syms []string
		if req.Params.Symbols != "" {
			syms = strings.Split(req.Params.Symbols, ",")
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, request{Conn: id, At: time.Now(), Action: req.Action, Symbols: syms})
		mute := f.mute
		reply := f.answer(req.Action, syms)
		f.mu.Unlock()
		if mute || reply == nil {
			continue
		}
		b, _ := json.Marshal(reply)
		if ws.Write(ctx, websocket.MessageText, b) != nil {
			return
		}
	}
}

type info map[string]string

// answer must be called with f.mu held.
func (f *fakeServer) answer(action string, syms []string) map[string]any {
	switch action {
	case "heartbeat":
		return map[string]any{"event": "heartbeat", "status": "ok"}
	case "subscribe":
		var ok, fails []info
		for _, s := range syms {
			switch {
			case !f.known(s):
				fails = append(fails, info{"symbol": s})
			case f.used[s]:
				ok = append(ok, info{"symbol": s})
			case len(f.used) >= f.limit:
				fails = append(fails, info{"symbol": s, "message": fakeLimitText})
			default:
				f.used[s] = true
				ok = append(ok, info{"symbol": s})
			}
		}
		return map[string]any{"event": "subscribe-status", "status": "ok", "success": ok, "fails": fails}
	case "unsubscribe":
		var ok []info
		for _, s := range syms {
			delete(f.used, s)
			ok = append(ok, info{"symbol": s})
		}
		return map[string]any{"event": "unsubscribe-status", "status": "ok", "success": ok}
	}
	return nil
}

func (f *fakeServer) requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reqs)
}

func (f *fakeServer) connCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

// drop closes every connection abruptly; with release the server forgets the charges.
func (f *fakeServer) drop(release bool) {
	f.mu.Lock()
	conns := slices.Clone(f.conns)
	if release {
		f.used = map[string]bool{}
	}
	f.mu.Unlock()
	for _, c := range conns {
		_ = c.CloseNow()
	}
}

func (f *fakeServer) setMute(v bool) {
	f.mu.Lock()
	f.mute = v
	f.mu.Unlock()
}

func (f *fakeServer) usedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.used)
}

func (f *fakeServer) release(symbol string) {
	f.mu.Lock()
	delete(f.used, symbol)
	f.mu.Unlock()
}

// push sends a price event on the connection with the given index.
func (f *fakeServer) push(conn int, symbol string, price float64, ts int64) {
	f.mu.Lock()
	ws := f.conns[conn]
	f.mu.Unlock()
	b := fmt.Appendf(nil, `{"event":"price","symbol":%q,"price":%v,"timestamp":%d}`, symbol, price, ts)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
		f.t.Error(err)
	}
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// fastConfig shrinks every timer so a test runs in well under a second.
func fastConfig(url string) Config {
	return Config{
		URL: url, Heartbeat: 40 * time.Millisecond, Silence: 200 * time.Millisecond,
		BackoffMin: 10 * time.Millisecond, BackoffMax: 40 * time.Millisecond,
		ReconcileEvery: 15 * time.Millisecond, LimitRetry: 60 * time.Millisecond, MaxSymbols: 500,
	}
}

type recorder struct {
	mu    sync.Mutex
	ticks []tickT
}

func (r *recorder) add(_ context.Context, t tickT) {
	r.mu.Lock()
	r.ticks = append(r.ticks, t)
	r.mu.Unlock()
}

func (r *recorder) all() []tickT {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ticks)
}

type fakeMetrics struct {
	mu          sync.Mutex
	reconnected int
	pending     int
}

func (m *fakeMetrics) Reconnected() {
	m.mu.Lock()
	m.reconnected++
	m.mu.Unlock()
}

func (m *fakeMetrics) PendingSymbols(n int) {
	m.mu.Lock()
	m.pending = n
	m.mu.Unlock()
}

func (m *fakeMetrics) get() (reconnected, pending int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reconnected, m.pending
}

// start runs a client until the test ends.
func start(t *testing.T, cfg Config, key string, rec *recorder, deps Deps) *Client {
	t.Helper()
	c := New(cfg, secret.Secret(key), rec.add, deps)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return c
}

func set(symbols ...string) map[string]int {
	m := map[string]int{}
	for _, s := range symbols {
		m[s] = 1
	}
	return m
}

func allKnown(string) bool { return true }

func stocks(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("S%03d", i)
	}
	return out
}

func noTick(context.Context, tickT) {}

type unsubLog struct {
	mu   sync.Mutex
	runs [][]string
}

func (u *unsubLog) add(s []string) {
	u.mu.Lock()
	u.runs = append(u.runs, slices.Clone(s))
	u.mu.Unlock()
}

func (u *unsubLog) get() [][]string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.runs)
}
