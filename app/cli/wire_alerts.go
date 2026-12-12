package cli

import (
	"context"
	"fmt"

	alerts "td-alerts/app/alerts/controller"
	repository "td-alerts/app/alerts/repository"
	"td-alerts/app/alerts/service"
	"td-alerts/app/platform/sqlite"
)

// alertsConfig holds the alerts module settings, read from ALERTS_* variables.
type alertsConfig struct {
	// DBPath is the SQLite file the alerts are read from. Until the modules share one
	// database handle in the wiring, every module that stores data opens the same file.
	DBPath string `env:"DB_PATH" envDefault:"var/td-alerts.db"`
}

func wireAlerts(w *wiring) error {
	db, err := sqlite.Open(context.Background(), w.cfg.Alerts.DBPath)
	if err != nil {
		return fmt.Errorf("alerts: %w", err)
	}
	w.controllers.AlertsController = alerts.New(service.New(repository.NewStore(db.Read)))
	w.workers = append(w.workers, func(ctx context.Context) error {
		<-ctx.Done()
		return db.Close()
	})
	return nil
}
