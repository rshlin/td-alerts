package cli

import (
	"context"
	"log/slog"
	"os"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/server"
	stream "td-alerts/app/stream/controller"
	streampg "td-alerts/app/stream/repository/postgres"
	streamlite "td-alerts/app/stream/repository/sqlite"
	"td-alerts/app/stream/service"
	feedworker "td-alerts/app/stream/worker"
)

// streamStore is the stream adapter: the service's Store plus the Load that restores the engine.
type streamStore interface {
	service.Store
	Load(ctx context.Context) (service.Snapshot, error)
	service.SymbolLoader
}

// streamConfig holds the stream module settings, read from STREAM_* variables (MAX_IDLE_SYMBOLS,
// FLUSH_INTERVAL, WARMUP_RETRY, WARMUP_SETTLE, WARMUP_CONCURRENCY).
type streamConfig struct {
	service.Config
}

// feedConfig holds the live feed settings, read from TWELVEDATA_WS_* variables (URL, HEARTBEAT,
// SILENCE, BACKOFF_MIN, BACKOFF_MAX, RECONCILE, LIMIT_RETRY, MAX_SYMBOLS); the API key is
// TWELVEDATA_API_KEY, shared with the REST client.
type feedConfig struct {
	feedworker.Config
}

// wireStream runs first: it builds the shared condition parser and the stream engine, restores the
// engine from the database before the HTTP server or any worker starts, serves POST /eval/ticks
// through the durable stream, and runs the flush of live ticks and the live feed as workers.
func wireStream(w *wiring) error {
	catalog, err := indicator.LoadCatalog()
	if err != nil {
		return err
	}
	w.parser = condition.NewParser(catalog)
	logger := w.logger
	if logger == nil {
		logger = slog.Default()
	}
	cfg := w.cfg.Stream.Config
	var store streamStore
	if w.store.pg {
		// The fence is nil (no fencing) with Solo.
		store = streampg.NewStore(w.store.write, streampg.WithFence(w.fence))
	} else {
		store = streamlite.NewStore(w.store.write)
	}
	snap, err := store.Load(context.Background())
	if err != nil {
		return err
	}
	deps := service.Deps{}
	if w.metrics != nil {
		// A live correction for a candle no longer kept or an untracked interval (ADR 0009).
		deps.CorrectionIgnored = func() { w.metrics.TickDropped("correction_ignored") }
	}
	var opts []service.Option
	if w.ownership != nil {
		// The engine keeps (rule, symbol) pairs only for owned symbols; Follow below moves them.
		opts = append(opts, service.WithOwnership(w.ownership))
	}
	w.engine = service.New(cfg, w.parser, deps, opts...)
	for _, sk := range w.engine.Restore(snap) {
		// The rule stays stored and listed; it is not evaluated until it compiles again.
		logger.Error("stored rule skipped: it no longer compiles", "rule_id", sk.RuleID, "user_id", sk.UserID, "err", sk.Err)
		if w.metrics != nil {
			w.metrics.RuleSkipped()
		}
	}
	logger.Info("stream restored", "rules", len(snap.Rules), "rule_states", len(snap.States),
		"symbols", len(snap.Symbols), "bars", len(snap.Bars))
	w.stream = service.NewStream(cfg, w.engine, store, func(err error) {
		// Memory is ahead of the disk: stop at once, scripts/run.sh restarts from the disk.
		logger.Error("stopping", "err", err)
		os.Exit(1)
	})
	if w.metrics != nil {
		w.stream.WithMetrics(w.metrics)
	}
	w.workers = append(w.workers, worker{name: "stream flush", run: w.stream.Run})
	w.controllers.StreamController = stream.New(w.stream, nil)
	feed := wireFeed(w, logger)
	// Follow restores gained symbols from the store and flushes, then drops, lost ones; it acknowledges
	// each change (Change.Done) and refreshes the feed's subscriptions.
	w.workers = append(w.workers, worker{name: "stream ownership", run: func(ctx context.Context) error {
		return w.stream.Follow(ctx, store, feed.Refresh, logger)
	}})
	return nil
}

// wireFeed runs the WebSocket feed into the durable stream: the engine's wanted symbols drive the
// subscriptions, read again after every rule change, and readiness needs the connection.
func wireFeed(w *wiring, logger *slog.Logger) *feedworker.Feed {
	deps := feedworker.FeedDeps{Log: logger}
	if w.metrics != nil {
		deps.Metrics = w.metrics
	}
	feed := feedworker.NewFeed(w.cfg.Feed.Config, w.cfg.MarketData.Client.APIKey, w.stream, w.engine.Wanted, deps)
	w.onRuleChange = append(w.onRuleChange, feed.Refresh)
	if w.readiness != nil {
		w.readiness.Register(server.Check{Name: "feed", Func: feed.Ready})
	}
	w.workers = append(w.workers, worker{name: "stream feed", run: feed.Run})
	return feed
}

// wireWarmUp runs after wireMarketData: the warm-up worker fetches /time_series for the live pairs that
// warm up (new, restored, or after a gap) at warm-up priority and merges the bars into the engine.
func wireWarmUp(w *wiring) error {
	logger := w.logger
	if logger == nil {
		logger = slog.Default()
	}
	warm := service.NewWarmUp(w.cfg.Stream.Config, w.stream, warmUpHistory{w.marketData}, service.WarmUpDeps{Log: logger})
	w.workers = append(w.workers, worker{name: "stream warm-up", run: warm.Run})
	return nil
}

// warmUpHistory is the warm-up's History over the market data service.
type warmUpHistory struct{ md *marketdata.Service }

func (h warmUpHistory) Bars(ctx context.Context, symbol, interval string, size int) ([]indicator.Bar, time.Time, error) {
	r, err := h.md.Intraday(ctx, symbol, interval, size)
	return r.Bars, r.Sent, err
}
