package cli

import rules "td-alerts/app/rules/controller"

// rulesConfig holds the rules module settings, read from RULES_* variables.
type rulesConfig struct{}

func wireRules(w *wiring) error {
	w.controllers.RulesController = rules.New()
	return nil
}
