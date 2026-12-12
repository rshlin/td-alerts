package service_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	rules "td-alerts/app/rules/domain"
	rulesvc "td-alerts/app/rules/service"
	"td-alerts/app/stream/service"
)

var _ rulesvc.RemoteEngine = (*service.Engine)(nil)

func applyRemote(t *testing.T, e *service.Engine, kind rules.ChangeKind, r rules.Rule) {
	t.Helper()
	if err := e.ApplyRemote(rules.Change{Kind: kind, Rule: r}); err != nil {
		t.Fatalf("apply remote %s: %v", r.ID, err)
	}
}

func TestApplyRemoteIsIdempotent(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	r1 := streamRule("r1", cmp(price, "gt", val(100)), sym)
	applyRemote(t, e, rules.ChangeCreate, r1)
	if got := fired(apply(t, e, tk(sym, 0, 101))); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v after remote create, want r1", got)
	}
	// A repeated create keeps the rule's state: still active, so it does not fire again.
	applyRemote(t, e, rules.ChangeCreate, r1)
	if got := fired(apply(t, e, tk(sym, 1, 102))); len(got) != 0 {
		t.Fatalf("fired %v after a repeated create, want nothing", got)
	}
	applyRemote(t, e, rules.ChangeDelete, rules.Rule{ID: "r1"})
	applyRemote(t, e, rules.ChangeDelete, rules.Rule{ID: "r1"})
	applyRemote(t, e, rules.ChangeDelete, rules.Rule{ID: "unknown"})
	if got := fired(apply(t, e, tk(sym, 2, 99), tk(sym, 3, 101))); len(got) != 0 {
		t.Fatalf("fired %v after remote delete, want nothing", got)
	}
}

func TestApplyRemoteRejectsBadInput(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	if err := e.ApplyRemote(rules.Change{Kind: rules.ChangeCreate, Rule: streamRule("r1", `{"bad":1}`, sym)}); err == nil {
		t.Fatal("a rule that does not compile was accepted")
	}
	if err := e.ApplyRemote(rules.Change{Kind: 9}); err == nil {
		t.Fatal("an unknown change kind was accepted")
	}
}

func TestResyncAddsRemovesAndKeeps(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	keep := streamRule("keep", cmp(price, "gt", val(100)), sym)
	gone := streamRule("gone", cmp(price, "gt", val(100)), sym)
	create(t, e, keep)
	create(t, e, gone)
	if got := fired(apply(t, e, tk(sym, 0, 101))); len(got) != 2 {
		t.Fatalf("fired %v, want keep and gone", got)
	}
	added := streamRule("added", cmp(price, "gt", val(100)), sym)
	broken := streamRule("broken", `{"bad":1}`, sym)
	stored := []rules.Rule{keep, added, broken}
	if err := e.Resync(context.Background(), func(context.Context) ([]rules.Rule, error) { return stored, nil }); err != nil {
		t.Fatal(err)
	}
	// keep stays active, gone is removed, added fires on its first tick.
	if got := fired(apply(t, e, tk(sym, 1, 102))); !slices.Equal(got, []string{"added@" + sym}) {
		t.Fatalf("fired %v after resync, want only added", got)
	}

	boom := errors.New("boom")
	err := e.Resync(context.Background(), func(context.Context) ([]rules.Rule, error) { return nil, boom })
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the load error", err)
	}
	if got := fired(apply(t, e, tk(sym, 2, 99), tk(sym, 3, 101))); len(got) != 2 {
		t.Fatalf("fired %v, want keep and added: a failed load changes nothing", got)
	}
}
