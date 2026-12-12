package cli

import daily "td-alerts/app/daily/controller"

// dailyConfig holds the daily module settings, read from DAILY_* variables.
type dailyConfig struct{}

func wireDaily(w *wiring) error {
	w.controllers.DailyController = daily.New()
	return nil
}
