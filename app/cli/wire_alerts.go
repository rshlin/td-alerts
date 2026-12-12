package cli

import (
	alerts "td-alerts/app/alerts/controller"
	alertslite "td-alerts/app/alerts/repository/sqlite"
	"td-alerts/app/alerts/service"
)

func wireAlerts(w *wiring) error {
	w.controllers.AlertsController = alerts.New(service.New(alertslite.NewStore(w.db.Read)))
	return nil
}
