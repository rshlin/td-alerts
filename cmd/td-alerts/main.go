// Command td-alerts is the alert engine. internal/app.Settings lists its environment
// variables.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/scan"
	"td-alerts/internal/adapters/decoder/stdjson"
	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/render"
	"td-alerts/internal/app"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

func main() {
	if err := run(); err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}

func run() error {
	settings, err := app.LoadSettings()
	if err != nil {
		return err
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: settings.LogLevel})))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal ends the process at once

	engine := app.NewEngine(settings, app.Deps{
		Journal:    firelog.New(firelog.Config{}),
		Store:      noRules{},
		NewDecoder: newDecoder(settings),
		Renderer:   render.New(),
	})

	streams, endStreams := context.WithCancel(context.Background())
	defer endStreams()
	server := &http.Server{
		Addr: settings.HTTPAddr,
		// TODO(task 7): attach httpapi.New here, and its rule store in place of noRules.
		Handler:           http.NotFoundHandler(),
		BaseContext:       func(net.Listener) context.Context { return streams },
		ReadHeaderTimeout: 5 * time.Second,
	}
	serving := make(chan error, 1)
	go func() {
		serving <- server.ListenAndServe()
		stop()
	}()
	slog.Info("started", "http", settings.HTTPAddr, "shards", settings.Shards, "feed", settings.Feed)
	if settings.Feed != "none" {
		var feed sync.WaitGroup
		feed.Go(func() { engine.RunFeed(ctx) })
		defer feed.Wait()
	}

	// Subscribers stay connected until the engine has delivered its last firings to
	// the journal.
	err = engine.Run(ctx)
	endStreams()
	closing, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err = errors.Join(err, server.Shutdown(closing))
	if serveErr := <-serving; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}

func newDecoder(s app.Settings) func() ports.Decoder {
	opts := decoder.Options{KeyExchange: s.SymbolKey == "symbol_exchange"}
	if s.Decoder == "stdjson" {
		return func() ports.Decoder { return stdjson.New(opts) }
	}
	return func() ports.Decoder { return scan.New(opts) }
}

// noRules is an empty store.
type noRules struct{ ports.RuleStore }

func (noRules) List(context.Context, string) ([]*domain.Rule, error) { return nil, nil }
