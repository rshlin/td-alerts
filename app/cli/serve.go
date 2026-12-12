package cli

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/gin-gonic/gin"
	"github.com/spf13/cobra"

	clustersvc "td-alerts/app/cluster/service"
	"td-alerts/app/condition"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/platform/metrics"
	rulesservice "td-alerts/app/rules/service"
	"td-alerts/app/server"
	streamservice "td-alerts/app/stream/service"
)

func newServeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Serve the API and run the engine until SIGINT or SIGTERM",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfig(nil)
			if err != nil {
				return err
			}
			// WithRequestID makes every record logged with a request's context carry its request_id.
			logger := slog.New(server.WithRequestID(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel})))
			slog.SetDefault(logger)
			gin.SetMode(gin.ReleaseMode)

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return serve(ctx, cfg, logger)
		},
	}
}

// wiring collects what the wire_<module>.go functions build.
type wiring struct {
	cfg    Config
	logger *slog.Logger
	// store is the one database of the process, opened before the modules are wired and closed after
	// the server and the workers have stopped.
	store       storage
	controllers server.Controllers
	// metrics records the service's metrics; each service takes the small interface it needs.
	metrics *metrics.Metrics
	// readiness holds the /readyz checks; a module that depends on something external registers one.
	readiness *server.Readiness
	// marketData is the one door to Twelve Data REST; the daily, news and stream wiring take it.
	marketData *marketdata.Service
	// dailyData is the daily candle and fundamentals cache over marketData, for daily rules and backtests.
	dailyData *marketdata.Daily
	// ownership says which symbols this instance owns: clustersvc.Solo with SQLite or one replica,
	// else cluster. wireCluster sets it first; stream, daily, news and /eval/ticks follow it.
	ownership clustersvc.Ownership
	// cluster is the Postgres cluster service, nil with Solo; serve runs it with runOrdered.
	cluster *clustersvc.Service
	// fence checks the leases inside the Postgres stores' commits; nil (no fencing) with Solo.
	fence clustersvc.Fence[*sql.Tx]
	// parser reads conditions against the one indicator catalog; wireStream builds it first, the others share it.
	parser *condition.Parser
	// rules is the rules service; wireRules builds it, the daily backtest reads rules through it.
	rules *rulesservice.Service
	// engine is the stream engine, restored from the database by wireStream before anything serves;
	// rules create and delete through it, and the live feed reads Wanted from it.
	engine *streamservice.Engine
	// stream applies ticks to the engine and commits every step: eval ticks and the live feed use it.
	stream *streamservice.Stream
	// onRuleChange runs after a rule was created or deleted; the daily (and news) workers add their
	// wake-up here, so a new rule is checked at once.
	onRuleChange []func()
	// workers run beside the HTTP server until the context is done; a worker that returns, with or
	// without an error, stops the whole process.
	workers []worker
}

// ruleChanged is the rules service's onChange: it calls every hook in onRuleChange.
func (w *wiring) ruleChanged() {
	for _, f := range w.onRuleChange {
		f()
	}
}

// worker is a named long-running function; the name appears in the log when it stops.
type worker struct {
	name string
	run  func(context.Context) error
}

// serve wires every module, then runs the HTTP server and the workers until ctx is done or one of
// them fails.
func serve(ctx context.Context, cfg Config, logger *slog.Logger) error {
	logger.InfoContext(ctx, "starting", "config", cfg)
	store, err := openStorage(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		if err := store.Close(); err != nil {
			logger.ErrorContext(ctx, "closing database", "err", err)
		}
	}()
	readiness := &server.Readiness{}
	readiness.Register(store.check())
	w := &wiring{cfg: cfg, logger: logger, store: store, metrics: metrics.New(), readiness: readiness}
	w.controllers.Health = server.Health{Readiness: readiness, Logger: logger}
	for _, wire := range []func(*wiring) error{wireCluster, wireStream, wireRules, wireAlerts, wireMarketData, wireWarmUp, wireDaily, wireNews} {
		if err := wire(w); err != nil {
			return err
		}
	}
	srv, err := server.New(cfg.HTTP, logger, w.controllers, server.WithMetrics(w.metrics.Handler()),
		server.WithEvalForwarding(w.ownership, cfg.InstanceID))
	if err != nil {
		return err
	}

	runs := append([]worker{{name: "http", run: srv.Run}}, w.workers...)
	if w.cluster != nil {
		err = runOrdered(ctx, logger, worker{name: "cluster", run: w.cluster.Run}, runs)
	} else {
		err = runAll(ctx, logger, runs)
	}
	logger.InfoContext(ctx, "stopped")
	return err
}

// runAll runs every worker until ctx is done or one returns; the first to return stops the rest.
// A worker that returns nil while ctx is still live is a bug, and the log says which one.
func runAll(ctx context.Context, logger *slog.Logger, runs []worker) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errs := make([]error, len(runs))
	var wg sync.WaitGroup
	for i, run := range runs {
		wg.Go(func() {
			errs[i] = run.run(ctx)
			if errs[i] == nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "worker stopped", "worker", run.name)
			}
			cancel()
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

// runOrdered runs first beside the others and stops it before them: when ctx is done or one of
// the others returns, first is stopped and waited for, and only then are the others stopped. The
// cluster service leaves this way while the HTTP server still forwards and the modules still
// flush the symbols it hands over.
func runOrdered(ctx context.Context, logger *slog.Logger, first worker, rest []worker) error {
	firstCtx, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	restCtx, stopRest := context.WithCancel(context.WithoutCancel(ctx))
	defer stopRest()
	restDone := make(chan error, 1)
	go func() {
		restDone <- runAll(restCtx, logger, rest)
		stopFirst()
	}()
	firstErr := first.run(firstCtx)
	if firstErr == nil && firstCtx.Err() == nil {
		logger.ErrorContext(ctx, "worker stopped", "worker", first.name)
	}
	stopRest()
	return errors.Join(firstErr, <-restDone)
}
