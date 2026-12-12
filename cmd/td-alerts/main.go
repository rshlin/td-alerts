// Command td-alerts is the alert engine. internal/app.Settings lists its environment
// variables.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"td-alerts/cmd/internal/service"
	"td-alerts/internal/app"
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
	if settings.Feed != "none" {
		return fmt.Errorf("FEED: %s is not connected yet", settings.Feed)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal ends the process at once

	s, err := service.New(settings)
	if err != nil {
		return err
	}
	slog.Info("started", "http", s.Addr(), "shards", settings.Shards, "feed", settings.Feed)
	return s.Run(ctx)
}
