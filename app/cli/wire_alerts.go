package cli

import (
	alerts "td-alerts/app/alerts/controller"
	repository "td-alerts/app/alerts/repository"
	"td-alerts/app/alerts/service"
)

func wireAlerts(w *wiring) error {
	w.controllers.AlertsController = alerts.New(service.New(repository.NewStore(w.db.Read)))
	return nil
}
