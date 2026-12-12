package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

var t0 = time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

var detected = time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)

func newParser(t testing.TB) *condition.Parser {
	t.Helper()
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return condition.NewParser(cat)
}

func newEngine(t testing.TB, cfg service.Config) *service.Engine {
	t.Helper()
	n := 0
	return service.New(cfg, newParser(t), service.Deps{
		Now:   func() time.Time { return detected },
		NewID: func() string { n++; return fmt.Sprintf("a%d", n) },
	})
}

func streamRule(id string, cond string, symbols ...string) rules.Rule {
	return rules.Rule{ID: id, UserID: "u1", Name: id, Symbols: symbols, Condition: json.RawMessage(cond), Class: rules.ClassStream}
}

func create(t testing.TB, e *service.Engine, r rules.Rule) {
	t.Helper()
	err := e.Change(context.Background(), rules.Change{Kind: rules.ChangeCreate, Rule: r}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatalf("create %s: %v", r.ID, err)
	}
}

func remove(t testing.TB, e *service.Engine, id string) {
	t.Helper()
	err := e.Change(context.Background(), rules.Change{Kind: rules.ChangeDelete, Rule: rules.Rule{ID: id, UserID: "u1"}}, func(context.Context) error { return nil })
	if err != nil {
		t.Fatalf("delete %s: %v", id, err)
	}
}

// tk is a tick of symbol at t0 + sec seconds, received one second later.
func tk(symbol string, sec float64, price float64) domain.Tick {
	ts := t0.Add(time.Duration(sec * float64(time.Second)))
	return domain.Tick{Symbol: symbol, Price: price, TS: ts, ReceivedAt: ts.Add(time.Second)}
}

func apply(t testing.TB, e *service.Engine, ticks ...domain.Tick) domain.Step {
	t.Helper()
	step, err := e.Apply(context.Background(), ticks)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return step
}

// fired lists "rule@symbol" of the step's alerts.
func fired(step domain.Step) []string {
	var out []string
	for _, a := range step.Alerts {
		out = append(out, a.RuleID+"@"+a.Symbol)
	}
	return out
}

func cmp(left, op, right string) string {
	return fmt.Sprintf(`{"left":%s,"op":%q,"right":%s}`, left, op, right)
}

func val(v float64) string { return fmt.Sprintf(`{"value":%v}`, v) }

const price = `{"price":{}}`

func sma(interval string, period int) string {
	return fmt.Sprintf(`{"indicator":{"name":"sma","interval":%q,"time_period":%d}}`, interval, period)
}
