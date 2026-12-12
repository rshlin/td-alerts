package cli

import alerts "td-alerts/app/alerts/controller"

// alertsConfig holds the alerts module settings, read from ALERTS_* variables.
type alertsConfig struct{}

func wireAlerts(w *wiring) error {
	w.controllers.AlertsController = alerts.New()
	return nil
}
