// Package httpapi serves rule management, alert streams and diagnostics over HTTP.
package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/pprof"
	"sync"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

const (
	defaultAddr       = "127.0.0.1:8080"
	defaultMaxOwners  = 1_000_000
	readHeaderTimeout = 10 * time.Second
	// tcpWriteBuffer holds several stream writes, so that one slow read of a
	// client does not stall its stream.
	tcpWriteBuffer = 4 << 20
)

// Rules is the part of the engine that changes live rules.
type Rules interface {
	// CreateRules returns one ack per rule, in any order.
	CreateRules(ctx context.Context, rules []*domain.Rule) ([]domain.RuleAck, error)
	// DeleteRule returns an ack that names the last tick the rule could fire on.
	DeleteRule(ctx context.Context, owner, id string) (domain.RuleAck, error)
}

// Deps is what the handler needs from the application.
type Deps struct {
	Rules   Rules
	Store   ports.RuleStore
	Journal ports.Journal
	Stats   func() any // answers /stats as JSON
	// RecordLatency gets the receive times of firings flushed at now, both in ns.
	// Insertion firings are left out. It must not retain recv.
	RecordLatency func(recv []int64, now int64)
	TSResolution  int64 // step of the feed's timestamps, ns
	// Complete is done once nothing will be appended to the journal any more: each
	// stream then ends when it has delivered everything. nil = never.
	Complete context.Context
	// MaxOwners limits the distinct owner names streams may ask for: the journal
	// keeps every name for good. 0 = 1,000,000.
	MaxOwners int
}

type api struct {
	Deps

	mu     sync.Mutex
	owners map[string]struct{} // names streams have asked for
}

// New returns the handler of all routes.
func New(d Deps) http.Handler {
	if d.MaxOwners <= 0 {
		d.MaxOwners = defaultMaxOwners
	}
	if d.Complete == nil {
		d.Complete = context.Background()
	}
	a := &api{Deps: d, owners: map[string]struct{}{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /rules", a.createRules)
	mux.HandleFunc("GET /rules", a.listRules)
	mux.HandleFunc("DELETE /rules/{id}", a.deleteRule)
	mux.HandleFunc("GET /alerts/stream", a.stream)
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, a.Stats()) })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

// NewServer returns a server for h; addr "" means 127.0.0.1:8080. It has no
// WriteTimeout, which would cut off every stream.
func NewServer(addr string, h http.Handler) *http.Server {
	if addr == "" {
		addr = defaultAddr
	}
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: readHeaderTimeout,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if tcp, ok := c.(*net.TCPConn); ok {
				_ = tcp.SetWriteBuffer(tcpWriteBuffer) // a smaller buffer is only slower
			}
			return ctx
		},
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}
