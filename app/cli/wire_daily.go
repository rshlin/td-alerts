package cli

import (
	"crypto/rand"
	"time"

	daily "td-alerts/app/daily/controller"
	dailypg "td-alerts/app/daily/repository/postgres"
	dailylite "td-alerts/app/daily/repository/sqlite"
	"td-alerts/app/daily/service"
	dailyworker "td-alerts/app/daily/worker"
)

// dailyConfig holds the daily module settings, read from DAILY_* variables: the live worker's
// CONCURRENCY and RETRY_AFTER.
type dailyConfig struct {
	Worker dailyworker.Config
}

// Validate checks the worker settings.
func (c dailyConfig) Validate() error { return c.Worker.Validate() }

// wireDaily builds the backtest over the rules service, the daily market data cache (the module's
// Source) and the shared condition parser, and the live daily worker, which wakes on every rule
// change; it runs after wireRules and wireMarketData.
func wireDaily(w *wiring) error {
	w.controllers.DailyController = daily.New(service.NewBacktester(w.rules, w.dailyData, w.parser))
	live := newDailyWorker(w, time.Now)
	w.onRuleChange = append(w.onRuleChange, live.Wake)
	w.workers = append(w.workers, worker{name: "daily", run: live.Run})
	return nil
}

// newDailyWorker builds the live daily worker on the clock of the market data (now), which its due
// times are compared with.
func newDailyWorker(w *wiring, now func() time.Time) *dailyworker.Worker {
	var store service.LiveStore
	if w.store.pg {
		// The fence is nil (no fencing) with Solo.
		store = dailypg.NewStore(w.store.write, w.store.read, dailypg.WithFence(w.fence))
	} else {
		store = dailylite.NewStore(w.store.write, w.store.read)
	}
	checker := service.NewChecker(w.dailyData, store, w.parser, now, rand.Text)
	var opts []dailyworker.Option
	if w.ownership != nil {
		// Only the owned symbols are checked; the worker calls Change.Done after handling Lost.
		opts = append(opts, dailyworker.WithOwnership(w.ownership))
	}
	return dailyworker.New(checker, w.cfg.Daily.Worker, now, w.logger, opts...)
}
