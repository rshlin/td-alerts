// Package httpapi serves rule management, alert streams and diagnostics over HTTP.
package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/pprof"
	"sync"
	"sync/atomic"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

const (
	defaultAddr          = "127.0.0.1:8080"
	defaultMaxOwners     = 1_000_000
	defaultWriteDeadline = 5 * time.Second
	defaultAckTimeout    = 5 * time.Second
	defaultMaxPending    = 1024
	maxKeys              = 100_000  // finished requests whose Idempotency-Key is remembered
	maxKeyedBytes        = 64 << 20 // of their replies
	readHeaderTimeout    = 10 * time.Second
	// tcpWriteBuffer holds several stream writes, so that one slow read of a
	// client does not stall its stream.
	tcpWriteBuffer = 4 << 20
)

// Rules is the part of the engine that changes live rules. An error that wraps
// ports.ErrUnavailable means that nothing has changed and a retry may succeed.
type Rules interface {
	// Ready returns when the engine has loaded the stored rules, or an error if it
	// would refuse a change now.
	Ready(ctx context.Context) error
	// CreateRules returns one ack per rule, in any order. After an error, unless it is
	// that of ctx, none of the rules is live.
	CreateRules(ctx context.Context, rules []*domain.Rule) ([]domain.RuleAck, error)
	// DeleteRule returns an ack that names the last tick the rule could fire on, or
	// ports.ErrRuleNotFound.
	DeleteRule(ctx context.Context, owner, id string) (domain.RuleAck, error)
}

// Deps is what the handler needs from the application.
type Deps struct {
	Rules   Rules
	Store   ports.RuleStore
	Journal ports.Journal
	// Stats answers /stats as JSON; clients is the number of open streams.
	Stats func(clients int) any
	// RecordLatency gets the receive times of firings flushed at now, both in ns.
	// Left out are insertion firings and those that are older than their stream. It must
	// not retain recv.
	RecordLatency func(recv []int64, now int64)
	Limits        domain.Limits // of the rules that POST accepts
	// WriteDeadline is how long a stream may take for one write before its client
	// counts as disconnected. 0 = 5 s.
	WriteDeadline time.Duration
	// Complete is done once nothing will be appended to the journal any more: each
	// stream then ends when it has delivered everything. nil = never.
	Complete context.Context
	// MaxOwners limits the distinct owner names streams may ask for: the journal
	// keeps every name for good. Owners with rules are never refused. 0 = 1,000,000.
	MaxOwners int
	// AckTimeout is how long a client waits for a rule change before it gets 503. The
	// change goes on. 0 = 5 s.
	AckTimeout time.Duration
	// MaxPending limits the unfinished rule changes, from before their store write until
	// their cleanup. It must not be above the limit of Rules, which would otherwise
	// refuse rules that are already stored. 0 = 1024.
	MaxPending int
}

// Handler serves all routes.
type Handler struct {
	http.Handler
	api *api
}

// Drain waits for the rule changes that go on without their clients. Afterwards no new one
// is accepted, and the store is not used by any.
func (h *Handler) Drain(ctx context.Context) error {
	for range cap(h.api.pending) {
		select {
		case h.api.pending <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

type api struct {
	Deps
	keys    *keyedChanges
	pending chan struct{} // holds one element per unfinished change, see Deps.MaxPending

	mu       sync.Mutex
	owners   map[string]struct{}  // names streams have asked for
	creating map[ruleKey]struct{} // from before they are stored until they are live or removed
	deleting map[ruleKey]*change

	clients atomic.Int64
}

// New returns the handler of all routes.
func New(d Deps) *Handler {
	if d.MaxOwners <= 0 {
		d.MaxOwners = defaultMaxOwners
	}
	if d.WriteDeadline <= 0 {
		d.WriteDeadline = defaultWriteDeadline
	}
	if d.Complete == nil {
		d.Complete = context.Background()
	}
	if d.AckTimeout <= 0 {
		d.AckTimeout = defaultAckTimeout
	}
	if d.MaxPending <= 0 {
		d.MaxPending = defaultMaxPending
	}
	a := &api{
		Deps: d, keys: newKeyedChanges(maxKeys, maxKeyedBytes), pending: make(chan struct{}, d.MaxPending),
		owners: map[string]struct{}{}, creating: map[ruleKey]struct{}{}, deleting: map[ruleKey]*change{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /rules", a.createRules)
	mux.HandleFunc("GET /rules", a.listRules)
	mux.HandleFunc("DELETE /rules/{id}", a.deleteRule)
	mux.HandleFunc("GET /alerts/stream", a.stream)
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, a.Stats(int(a.clients.Load())))
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return &Handler{mux, a}
}

// NewServer returns a server for h; addr "" means 127.0.0.1:8080. It has no
// WriteTimeout, which would cut off every stream.
func NewServer(addr string, h http.Handler) *http.Server {
	if addr == "" {
		addr = defaultAddr
	}
	unused := &unusedConns{conns: map[net.Conn]struct{}{}}
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if tcp, ok := c.(*net.TCPConn); ok {
				_ = tcp.SetWriteBuffer(tcpWriteBuffer) // a smaller buffer is only slower
			}
			return ctx
		},
		ConnState: unused.track,
	}
	srv.RegisterOnShutdown(unused.close)
	return srv
}

// unusedConns are the connections without a request so far, such as those a browser
// opens in advance. Shutdown would wait 5 s for them.
type unusedConns struct {
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

// track implements http.Server.ConnState.
func (u *unusedConns) track(c net.Conn, state http.ConnState) {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case state != http.StateNew:
		delete(u.conns, c)
	case u.closed: // accepted just before the listener was closed
		_ = c.Close()
	default:
		u.conns[c] = struct{}{}
	}
}

func (u *unusedConns) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.closed = true
	for c := range u.conns {
		_ = c.Close()
	}
}

// reply is a complete JSON answer, which can be sent more than once.
type reply struct {
	status int
	body   []byte
}

func newReply(status int, v any) reply {
	body, err := json.Marshal(v)
	if err != nil {
		return newReply(http.StatusInternalServerError, errorJSON(err))
	}
	return reply{status, append(body, '\n')}
}

func (r reply) send(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(r.status)
	_, _ = w.Write(r.body)
}

func errorJSON(err error) map[string]string { return map[string]string{"error": err.Error()} }

func writeJSON(w http.ResponseWriter, status int, v any) { newReply(status, v).send(w) }

func writeError(w http.ResponseWriter, status int, err error) { writeJSON(w, status, errorJSON(err)) }
