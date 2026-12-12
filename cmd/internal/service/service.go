// Package service puts the alert engine behind its HTTP API and the demo page.
// cmd/td-alerts serves it and cmd/bench tests the same one.
package service

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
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
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

const (
	// defaultDrainTimeout bounds two steps of a shutdown, one after the other: how long
	// the engine may wait for room in the journal, and then how long open streams may
	// take to deliver the rest of it.
	defaultDrainTimeout = 5 * time.Second
	// changesTimeout bounds how long rule changes may then take to finish their store
	// writes. It is separate because the streams may have used up all of drainTimeout.
	changesTimeout = 2 * time.Second
)

// Service must be run to release what New has opened.
type Service struct {
	Engine *app.Engine

	feed     bool
	api      *httpapi.Handler
	store    *rulestore.Store
	journal  *firelog.Log
	listener net.Listener
	server   *http.Server
	complete context.CancelFunc // see httpapi.Deps.Complete

	drainTimeout time.Duration // defaultDrainTimeout, less in tests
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
	api := httpapi.New(httpapi.Deps{
		Rules: engine, Store: store, Journal: journal,
		Stats: func(clients int) any {
			stats := engine.Stats()
			stats.Clients = clients
			return stats
		},
		RecordLatency: engine.RecordLatency,
		Limits: domain.Limits{
			TSResolution: int64(s.TSResolution), MaxSeriesN: s.MaxSeriesN, MaxWindow: int64(s.MaxWindow),
		},
		WriteDeadline: s.WriteDeadline,
		Complete:      complete,
		AckTimeout:    s.AckTimeout,
		MaxPending:    s.MaxPending,
	})
	mux.Handle("/", api)
	return &Service{
		Engine:   engine,
		feed:     s.Feed != "none",
		api:      api,
		store:    store,
		journal:  journal,
		listener: listener,
		server:   httpapi.NewServer(s.HTTPAddr, mux),
		complete: finish,

		drainTimeout: defaultDrainTimeout,
	}, nil
}

// Addr returns the address that is being listened on.
func (s *Service) Addr() string { return s.listener.Addr().String() }

// Run serves, and reads the feed of the settings, until ctx is done. Before it returns,
// connected clients get every firing of the ticks that were received, with two limits: if
// slow clients keep the engine from storing its firings for longer than drainTimeout, the
// rest is dropped and counted, and a client that then needs longer than drainTimeout for
// what is stored is cut off.
func (s *Service) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	serving := make(chan error, 1)
	go func() {
		serving <- s.server.Serve(s.listener)
		stop()
	}()

	var feed sync.WaitGroup
	if s.feed {
		feed.Go(func() { s.Engine.RunFeed(ctx) })
	}

	stored := make(chan struct{})
	go func() {
		<-ctx.Done()
		select {
		case <-stored:
		case <-time.After(s.drainTimeout):
			_ = s.journal.Close() // Append no longer waits
		}
	}()
	err := s.Engine.Run(ctx)
	close(stored)
	if n := s.journal.Stats().Dropped; n > 0 {
		slog.Warn("alerts dropped at shutdown: clients were too slow", "alerts", n, "after", s.drainTimeout)
	}
	feed.Wait()
	s.complete()
	closing, cancel := context.WithTimeout(context.Background(), s.drainTimeout)
	defer cancel()
	if s.server.Shutdown(closing) != nil {
		slog.Warn("connections cut off at shutdown", "after", s.drainTimeout)
		_ = s.server.Close()
	}
	draining, cancelDrain := context.WithTimeout(context.Background(), changesTimeout)
	defer cancelDrain()
	if s.api.Drain(draining) != nil {
		slog.Warn("rule changes cut off at shutdown", "after", changesTimeout)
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
