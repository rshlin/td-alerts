package cli

import (
	"td-alerts/app/condition"
	daily "td-alerts/app/daily/controller"
	"td-alerts/app/daily/service"
	"td-alerts/app/indicator"
	"td-alerts/app/rules/repository"
)

// dailyConfig holds the daily module settings, read from DAILY_* variables.
type dailyConfig struct{}

// wireDaily builds the backtest over the rule store and the daily market data cache (the module's Source).
func wireDaily(w *wiring) error {
	catalog, err := indicator.LoadCatalog()
	if err != nil {
		return err
	}
	backtests := service.NewBacktester(repository.NewStore(w.db.Write, w.db.Read), w.dailyData, condition.NewParser(catalog))
	w.controllers.DailyController = daily.New(backtests)
	return nil
}
