// Command td-alerts is the alert engine. internal/app.Settings lists its environment
// variables.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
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

	if os.Getenv("GOMEMLIMIT") == "" {
		slog.Info("memory limit set, GOMEMLIMIT overrides it", "bytes", limitMemory(settings))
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

// limitMemory sets a ceiling for everything besides the log and the history, which stay
// live once they are full. It leaves as much again as they take, and 1 GiB: a limit close
// to what is live would keep the garbage collector running all the time. With the default
// GOGC it acts only when more than about 512 MiB of other memory is live.
func limitMemory(s app.Settings) (bytes int64) {
	const tick, other = 24, 1 << 30
	bytes = 2*int64(s.LogBytes+s.HistoryBudget*tick) + other
	debug.SetMemoryLimit(bytes)
	return bytes
}
