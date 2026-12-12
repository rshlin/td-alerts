package cli

import (
	"crypto/rand"
	"time"

	rules "td-alerts/app/rules/controller"
	"td-alerts/app/rules/repository"
	"td-alerts/app/rules/service"
)

// rulesConfig holds the rules module settings, read from RULES_* variables.
type rulesConfig struct{}

// wireRules builds the rules service over the stream (wireStream runs first): create and delete
// take the engine lock, write SQLite, then change the engine's index.
func wireRules(w *wiring) error {
	w.rules = service.New(repository.NewStore(w.db.Write, w.db.Read), w.parser,
		w.stream, w.ruleChanged, time.Now, rand.Text)
	w.controllers.RulesController = rules.New(w.rules)
	return nil
}
