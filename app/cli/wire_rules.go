package cli

import (
	"crypto/rand"
	"time"

	rules "td-alerts/app/rules/controller"
	rulespg "td-alerts/app/rules/repository/postgres"
	ruleslite "td-alerts/app/rules/repository/sqlite"
	"td-alerts/app/rules/service"
)

// wireRules builds the rules service over the stream (wireStream runs first): create and delete
// take the engine lock, write SQLite, then change the engine's index.
func wireRules(w *wiring) error {
	var store service.Store
	if w.store.pg {
		store = rulespg.NewStore(w.store.write, w.store.read)
	} else {
		store = ruleslite.NewStore(w.store.write, w.store.read)
	}
	w.rules = service.New(store, w.parser,
		w.stream, w.ruleChanged, time.Now, rand.Text)
	w.controllers.RulesController = rules.New(w.rules)
	return nil
}
