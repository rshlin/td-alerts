package cli

import (
	daily "td-alerts/app/daily/controller"
	"td-alerts/app/daily/service"
)

// dailyConfig holds the daily module settings, read from DAILY_* variables.
type dailyConfig struct{}

// wireDaily builds the backtest over the rules service, the daily market data cache (the module's
// Source) and the shared condition parser; it runs after wireRules and wireMarketData.
func wireDaily(w *wiring) error {
	w.controllers.DailyController = daily.New(service.NewBacktester(w.rules, w.dailyData, w.parser))
	return nil
}
