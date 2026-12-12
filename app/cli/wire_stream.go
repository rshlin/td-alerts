package cli

import (
	"context"
	"log/slog"
	"os"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	stream "td-alerts/app/stream/controller"
	"td-alerts/app/stream/repository"
	"td-alerts/app/stream/service"
)

// streamConfig holds the stream module settings, read from STREAM_* variables (MAX_IDLE_SYMBOLS,
// FLUSH_INTERVAL).
type streamConfig struct {
	service.Config
}

// wireStream builds the stream engine and restores it from the database, before the HTTP server or
// any worker starts, then runs the flush of live ticks as a worker.
func wireStream(w *wiring) error {
	catalog, err := indicator.LoadCatalog()
	if err != nil {
		return err
	}
	cfg := w.cfg.Stream.Config
	store := repository.NewStore(w.db.Write)
	snap, err := store.Load(context.Background())
	if err != nil {
		return err
	}
	w.engine = service.New(cfg, condition.NewParser(catalog), service.Deps{})
	if err := w.engine.Restore(snap); err != nil {
		return err
	}
	logger := w.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("stream restored", "rules", len(snap.Rules), "rule_states", len(snap.States),
		"symbols", len(snap.Symbols), "bars", len(snap.Bars))
	w.stream = service.NewStream(cfg, w.engine, store, func(err error) {
		// Memory is ahead of the disk: stop at once, scripts/run.sh restarts from the disk.
		logger.Error("stopping", "err", err)
		os.Exit(1)
	})
	w.workers = append(w.workers, worker{name: "stream flush", run: w.stream.Run})
	w.controllers.StreamController = stream.New()
	return nil
}
