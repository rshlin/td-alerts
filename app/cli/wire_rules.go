package cli

import (
	"crypto/rand"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/controller"
	"td-alerts/app/rules/repository"
	"td-alerts/app/rules/service"
)

// rulesConfig holds the rules module settings, read from RULES_* variables.
type rulesConfig struct{}

// ruleChanged wakes whoever registered in w.ruleChanged (the daily and news workers).
func ruleChanged(w *wiring) {
	for _, wake := range w.ruleChanged {
		wake()
	}
}

// wireRules builds the rules service over the stream (wireStream runs first): create and delete
// take the engine lock, write SQLite, then change the engine's index.
func wireRules(w *wiring) error {
	catalog, err := indicator.LoadCatalog()
	if err != nil {
		return err
	}
	svc := service.New(repository.NewStore(w.db.Write, w.db.Read), condition.NewParser(catalog),
		w.stream, func() { ruleChanged(w) }, time.Now, rand.Text)
	w.controllers.RulesController = rules.New(svc)
	return nil
}
