// Package repotest is the contract suite every daily store adapter passes. It is test
// support: import it from _test.go files only.
package repotest

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/daily/domain"
	"td-alerts/app/daily/service"
	rules "td-alerts/app/rules/domain"
)

// Opener opens a fresh migrated database for t; reopen closes it and opens the same
// database again, as a restart does.
type Opener func(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB))

// Adapter is the adapter under test.
type Adapter struct {
	// NewStore returns the adapter's store over write and read.
	NewStore func(write, read *sql.DB) service.LiveStore
	// Rebind turns the ? placeholders of the suite's raw SQL into the database's own.
	Rebind func(query string) string
	// Blocked reports that another session waits on a lock held by an open transaction.
	Blocked func(db *sql.DB) bool
}

// Run runs the suite against the adapter.
func Run(t *testing.T, open Opener, a Adapter) {
	tests := []struct {
		name string
		run  func(t *testing.T, e env)
	}{
		{"TestDailyRulesListsOnlyDailyRules", testDailyRulesListsOnlyDailyRules},
		{"TestCommitAndProgress", testCommitAndProgress},
		{"TestProgressOfNoRules", testProgressOfNoRules},
		{"TestCommitSkipsDeletedRule", testCommitSkipsDeletedRule},
		{"TestCommitRacesDelete", testCommitRacesDelete},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			write, read, _ := open(t)
			tc.run(t, env{a: a, write: write, read: read, store: a.NewStore(write, read)})
		})
	}
}

type env struct {
	a           Adapter
	write, read *sql.DB
	store       service.LiveStore
}

func (e env) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := e.write.Exec(e.a.Rebind(query), args...); err != nil {
		t.Fatal(err)
	}
}

func (e env) count(t *testing.T, table string) (n int) {
	t.Helper()
	if err := e.read.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rule inserts a rule.
func (e env) rule(t *testing.T, id, userID, symbols, cond, class string, createdAt int64) {
	t.Helper()
	e.exec(t, `INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES (?, ?, 'n', ?, ?, ?, ?)`,
		id, userID, symbols, cond, class, createdAt)
}

func testDailyRulesListsOnlyDailyRules(t *testing.T, e env) {
	e.rule(t, "d2", "u2", `["MSFT"]`, `{"b":1}`, "daily", 2)
	e.rule(t, "s1", "u1", `["EVAL:A"]`, `{}`, "stream", 0)
	e.rule(t, "d1", "u1", `["AAPL","BTC/USD"]`, `{"a":1}`, "daily", 1)
	got, err := e.store.DailyRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []rules.Rule{
		{ID: "d1", UserID: "u1", Symbols: []string{"AAPL", "BTC/USD"}, Condition: []byte(`{"a":1}`), Class: rules.ClassDaily},
		{ID: "d2", UserID: "u2", Symbols: []string{"MSFT"}, Condition: []byte(`{"b":1}`), Class: rules.ClassDaily},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("daily rules = %+v, want %+v", got, want)
	}
}

// A commit writes alerts, states and cursors together; Progress reads them back per symbol; a later
// commit moves the cursor; rows of a deleted rule are skipped instead of failing the commit.
func testCommitAndProgress(t *testing.T, e env) {
	ctx := context.Background()
	e.rule(t, "r1", "u1", `["AAPL"]`, `{}`, "daily", 0)
	e.rule(t, "r2", "u1", `["AAPL"]`, `{}`, "daily", 0)
	d1 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	d2 := d1.AddDate(0, 0, 1)
	now := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)

	err := e.store.Commit(ctx, domain.Commit{
		Alerts: []alerts.Alert{{ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "AAPL", TriggeredAt: d1, DetectedAt: now}},
		States: []rules.RuleState{{RuleID: "r1", Symbol: "AAPL", Active: true}},
		Cursors: []domain.Cursor{
			{RuleID: "r1", Symbol: "AAPL", Date: d1},
			{RuleID: "r2", Symbol: "AAPL", Date: d1},
			{RuleID: "r1", Symbol: "MSFT", Date: d2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.store.Progress(ctx, "AAPL", []string{"r1", "r2", "r3"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]domain.Progress{"r1": {Active: true, Cursor: d1}, "r2": {Cursor: d1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("progress = %+v, want %+v", got, want)
	}

	// The cursor moves; r2 is deleted before its rows are written.
	e.exec(t, `DELETE FROM rules WHERE id = 'r2'`)
	err = e.store.Commit(ctx, domain.Commit{
		Alerts:  []alerts.Alert{{ID: "a2", UserID: "u1", RuleID: "r2", Symbol: "AAPL", TriggeredAt: d2, DetectedAt: now}},
		States:  []rules.RuleState{{RuleID: "r1", Symbol: "AAPL", Active: false}, {RuleID: "r2", Symbol: "AAPL", Active: true}},
		Cursors: []domain.Cursor{{RuleID: "r1", Symbol: "AAPL", Date: d2}, {RuleID: "r2", Symbol: "AAPL", Date: d2}},
	})
	if err != nil {
		t.Fatalf("commit with a deleted rule: %v", err)
	}
	got, err = e.store.Progress(ctx, "AAPL", []string{"r1", "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]domain.Progress{"r1": {Cursor: d2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("progress = %+v, want %+v", got, want)
	}
	if n := e.count(t, "alerts"); n != 1 {
		t.Errorf("%d alerts, want 1 (the deleted rule's alert is skipped)", n)
	}
	if n := e.count(t, "daily_cursors"); n != 2 {
		t.Errorf("%d cursors, want 2", n)
	}
}

func testProgressOfNoRules(t *testing.T, e env) {
	got, err := e.store.Progress(context.Background(), "AAPL", nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("progress = %v, %v", got, err)
	}
}

// deletedCommit is a pass that writes an alert, a state and a cursor of rule r.
func deletedCommit(r string) domain.Commit {
	d := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	return domain.Commit{
		Alerts:  []alerts.Alert{{ID: "a-" + r, UserID: "u1", RuleID: r, Symbol: "AAPL", TriggeredAt: d, DetectedAt: d.Add(time.Hour)}},
		States:  []rules.RuleState{{RuleID: r, Symbol: "AAPL", Active: true}},
		Cursors: []domain.Cursor{{RuleID: r, Symbol: "AAPL", Date: d}},
	}
}

// A rule deleted between Progress and Commit: the commit succeeds and writes nothing of it.
func testCommitSkipsDeletedRule(t *testing.T, e env) {
	ctx := context.Background()
	e.rule(t, "r1", "u1", `["AAPL"]`, `{}`, "daily", 0)
	if _, err := e.store.Progress(ctx, "AAPL", []string{"r1"}); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `DELETE FROM rules WHERE id = ?`, "r1")
	if err := e.store.Commit(ctx, deletedCommit("r1")); err != nil {
		t.Fatalf("commit of a deleted rule: %v", err)
	}
	for _, table := range []string{"alerts", "rule_state", "daily_cursors"} {
		if n := e.count(t, table); n != 0 {
			t.Errorf("%d rows in %s, want 0", n, table)
		}
	}
}

// A rule deleted while its commit is in flight, in a fixed order: (1) transaction B deletes the
// rule; (2) the commit starts and waits on B; (3) B commits; (4) the commit returns nil and leaves
// no alert, state or cursor of the rule.
func testCommitRacesDelete(t *testing.T, e env) {
	ctx := context.Background()
	e.rule(t, "r1", "u1", `["AAPL"]`, `{}`, "daily", 0)
	b, err := e.write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Rollback() }()
	if _, err := b.ExecContext(ctx, e.a.Rebind(`DELETE FROM rules WHERE id = ?`), "r1"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- e.store.Commit(ctx, deletedCommit("r1")) }()
	deadline := time.Now().Add(10 * time.Second)
	for !e.a.Blocked(e.read) {
		if time.Now().After(deadline) {
			t.Fatal("the commit never waited on the delete")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := b.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("commit racing a delete: %v", err)
	}
	for _, table := range []string{"alerts", "rule_state", "daily_cursors"} {
		if n := e.count(t, table); n != 0 {
			t.Errorf("%d rows in %s, want 0", n, table)
		}
	}
}
