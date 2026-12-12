package cli

import (
	alerts "td-alerts/app/alerts/controller"
	alertspg "td-alerts/app/alerts/repository/postgres"
	alertslite "td-alerts/app/alerts/repository/sqlite"
	"td-alerts/app/alerts/service"
)

func wireAlerts(w *wiring) error {
	var store service.Store
	if w.store.pg {
		store = alertspg.NewStore(w.store.read)
	} else {
		store = alertslite.NewStore(w.store.read)
	}
	w.controllers.AlertsController = alerts.New(service.New(store))
	return nil
}
