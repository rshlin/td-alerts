package cli

import (
	alerts "td-alerts/app/alerts/controller"
	repository "td-alerts/app/alerts/repository"
	"td-alerts/app/alerts/service"
)

// alertsConfig holds the alerts module settings, read from ALERTS_* variables.
type alertsConfig struct{}

func wireAlerts(w *wiring) error {
	w.controllers.AlertsController = alerts.New(service.New(repository.NewStore(w.db.Read)))
	return nil
}
