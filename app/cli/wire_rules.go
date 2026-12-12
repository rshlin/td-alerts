package cli

import (
	"context"
	"crypto/rand"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/controller"
	"td-alerts/app/rules/domain"
	"td-alerts/app/rules/repository"
	"td-alerts/app/rules/service"
)

// rulesConfig holds the rules module settings, read from RULES_* variables.
type rulesConfig struct{}

// directEngine applies a change by running persist alone. The stream engine replaces it when it
// exists; until then there is no index to keep in step.
type directEngine struct{}

func (directEngine) Change(ctx context.Context, _ domain.Change, persist func(context.Context) error) error {
	return persist(ctx)
}

func wireRules(w *wiring) error {
	catalog, err := indicator.LoadCatalog()
	if err != nil {
		return err
	}
	w.parser = condition.NewParser(catalog)
	w.rules = service.New(repository.NewStore(w.db.Write, w.db.Read), w.parser,
		directEngine{}, w.ruleChanged, time.Now, rand.Text)
	w.controllers.RulesController = rules.New(w.rules)
	return nil
}
