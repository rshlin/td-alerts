package cli

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/gin-gonic/gin"
	"github.com/spf13/cobra"

	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/server"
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
			logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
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
	cfg         Config
	logger      *slog.Logger
	controllers server.Controllers
	// marketData is the one door to Twelve Data REST; the daily, news and stream wiring take it.
	marketData *marketdata.Service
	// workers run beside the HTTP server until the context is done; a worker that returns, with or
	// without an error, stops the whole process.
	workers []func(context.Context) error
}

// serve wires every module, then runs the HTTP server and the workers until ctx is done or one of
// them fails.
func serve(ctx context.Context, cfg Config, logger *slog.Logger) error {
	logger.InfoContext(ctx, "starting", "config", cfg)
	w := &wiring{cfg: cfg, logger: logger}
	for _, wire := range []func(*wiring) error{wireRules, wireAlerts, wireStream, wireMarketData, wireDaily, wireNews} {
		if err := wire(w); err != nil {
			return err
		}
	}
	srv, err := server.New(cfg.HTTP, logger, w.controllers)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	runs := append([]func(context.Context) error{srv.Run}, w.workers...)
	errs := make([]error, len(runs))
	var wg sync.WaitGroup
	for i, run := range runs {
		wg.Go(func() {
			errs[i] = run(ctx)
			cancel()
		})
	}
	wg.Wait()
	logger.InfoContext(ctx, "stopped")
	return errors.Join(errs...)
}
