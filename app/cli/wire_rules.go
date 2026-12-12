package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	rules "td-alerts/app/rules/controller"
	rulespg "td-alerts/app/rules/repository/postgres"
	ruleslite "td-alerts/app/rules/repository/sqlite"
	"td-alerts/app/rules/service"
	rulesworker "td-alerts/app/rules/worker"
)

// wireRules builds the rules service over the stream (wireStream runs first): create and delete
// take the engine lock, write SQLite, then change the engine's index.
func wireRules(w *wiring) error {
	var store service.Store
	if w.store.pg {
		pg := rulespg.NewStore(w.store.write, w.store.read)
		store = pg
		wireRulesListener(w, pg)
	} else {
		store = ruleslite.NewStore(w.store.write, w.store.read)
	}
	w.rules = service.New(store, w.parser,
		w.stream, w.ruleChanged, time.Now, rand.Text)
	w.controllers.RulesController = rules.New(w.rules)
	return nil
}

// wireRulesListener runs the LISTEN worker on Postgres: a rule created or deleted on any instance
// reaches this engine (and the daily, news and feed hooks) at once, and all rules are resynced
// periodically and after each reconnect. Every notification and resync also re-reads the cluster's
// wanted symbols. The worker starts after wiring, so after wireStream's Restore.
func wireRulesListener(w *wiring, store *rulespg.Store) {
	remote := service.NewRemote(store, w.engine, w.ruleChanged)
	refresh := func(ctx context.Context) error {
		if w.cluster == nil {
			return nil
		}
		return w.cluster.RefreshWanted(ctx)
	}
	l := rulesworker.New(rulesworker.Options{URL: w.cfg.DatabaseURL.Reveal(), Channel: rulespg.Channel, Logger: w.logger},
		rulesworker.Handlers{
			Changed: func(ctx context.Context, id string) error {
				return errors.Join(remote.Changed(ctx, id), refresh(ctx))
			},
			Resync: func(ctx context.Context) error {
				return errors.Join(remote.Resync(ctx), refresh(ctx))
			},
		})
	w.workers = append(w.workers, worker{name: "rules listener", run: l.Run})
}
