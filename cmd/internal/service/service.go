// Package service puts the alert engine behind its HTTP API and the demo page.
// cmd/td-alerts serves it and cmd/bench tests the same one.
package service

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/scan"
	"td-alerts/internal/adapters/decoder/stdjson"
	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/httpapi"
	"td-alerts/internal/adapters/render"
	"td-alerts/internal/adapters/rulestore"
	"td-alerts/internal/adapters/web"
	"td-alerts/internal/app"
	"td-alerts/internal/ports"
)

// drainTimeout bounds how long open streams may take to deliver the rest of the
// journal at shutdown.
const drainTimeout = 5 * time.Second

// Service must be run to release what New has opened.
type Service struct {
	Engine *app.Engine

	store    *rulestore.Store
	journal  *firelog.Log
	listener net.Listener
	server   *http.Server
	complete context.CancelFunc // see httpapi.Deps.Complete
}

// New opens the rule store and the port.
func New(s app.Settings) (*Service, error) {
	store, err := rulestore.Open(s.RulesDB)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", s.HTTPAddr)
	if err != nil {
		return nil, errors.Join(err, store.Close())
	}
	journal := firelog.New(firelog.Config{LogBytes: int64(s.LogBytes), Grace: s.Grace, WriteDeadline: s.WriteDeadline})
	engine := app.NewEngine(s, app.Deps{
		Journal: journal, Store: store, NewDecoder: newDecoder(s), Renderer: render.New(),
	})
	complete, finish := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", web.Page)
	mux.Handle("/", httpapi.New(httpapi.Deps{
		Rules: engine, Store: store, Journal: journal,
		Stats: func(clients int) any {
			stats := engine.Stats()
			stats.Clients = clients
			return stats
		},
		RecordLatency: engine.RecordLatency,
		TSResolution:  int64(s.TSResolution),
		WriteDeadline: s.WriteDeadline,
		Complete:      complete,
	}))
	return &Service{
		Engine:   engine,
		store:    store,
		journal:  journal,
		listener: listener,
		server:   httpapi.NewServer(s.HTTPAddr, mux),
		complete: finish,
	}, nil
}

// Addr returns the address that is being listened on.
func (s *Service) Addr() string { return s.listener.Addr().String() }

// Run serves until ctx is done. Before it returns, connected clients get every firing
// of the ticks that were received, unless one of them takes longer than drainTimeout.
func (s *Service) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	serving := make(chan error, 1)
	go func() {
		serving <- s.server.Serve(s.listener)
		stop()
	}()

	err := s.Engine.Run(ctx)
	s.complete()
	closing, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()
	if s.server.Shutdown(closing) != nil {
		slog.Warn("connections cut off at shutdown", "after", drainTimeout)
		_ = s.server.Close()
	}
	if serveErr := <-serving; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return errors.Join(err, s.journal.Close(), s.store.Close())
}

func newDecoder(s app.Settings) func() ports.Decoder {
	opts := decoder.Options{KeyExchange: s.SymbolKey == "symbol_exchange"}
	if s.Decoder == "stdjson" {
		return func() ports.Decoder { return stdjson.New(opts) }
	}
	return func() ports.Decoder { return scan.New(opts) }
}
