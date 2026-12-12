// Package repotest is the contract both news store adapters pass: Run runs every
// test on a database the Opener gives. Test support only: import it from _test.go files.
package repotest

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/news/domain"
	"td-alerts/app/news/service"
	rules "td-alerts/app/rules/domain"
)

// Opener opens a fresh migrated database for t; reopen closes it and opens the same one again.
type Opener func(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB))

// Adapter is the store under test and the dialect of the test-only SQL.
type Adapter struct {
	// NewStore builds the store over the writer and the read pool.
	NewStore func(write, read *sql.DB) service.Store
	// Rebind turns ? placeholders into the database's own.
	Rebind func(query string) string
	// Blocked reports that another session waits on a lock.
	Blocked func(db *sql.DB) bool
}

// Run runs the contract on databases from open.
func Run(t *testing.T, open Opener, a Adapter) {
	tests := []struct {
		name string
		run  func(t *testing.T, e env)
	}{
		{"TestDailyRulesCarryTheCreationTime", testDailyRulesCarryTheCreationTime},
		{"TestCommitAndProgress", testCommitAndProgress},
		{"TestCommitSkipsDeletedRules", testCommitSkipsDeletedRules},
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
	store       service.Store
}

func (e env) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := e.write.Exec(e.a.Rebind(query), args...); err != nil {
		t.Fatal(err)
	}
}

func (e env) count(t *testing.T, query string) (n int) {
	t.Helper()
	if err := e.read.QueryRow(e.a.Rebind(query)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

const insertRule = `INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`

func testDailyRulesCarryTheCreationTime(t *testing.T, e env) {
	created := time.Date(2026, 12, 3, 12, 0, 0, 123, time.UTC)
	e.exec(t, insertRule, "d1", "u1", "n", `["AAPL"]`, `{"news":{}}`, "daily", created.UnixNano())
	e.exec(t, insertRule, "s1", "u1", "n", `["EVAL:A"]`, `{}`, "stream", 0)
	got, err := e.store.DailyRules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []rules.Rule{{ID: "d1", UserID: "u1", Symbols: []string{"AAPL"}, Condition: []byte(`{"news":{}}`), Class: rules.ClassDaily, CreatedAt: created}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rules = %+v, want %+v", got, want)
	}
}

// A baseline (also an empty one) and the decided ids round-trip through Progress; deciding a baseline
// id clears its flag; another symbol is separate.
func testCommitAndProgress(t *testing.T, e env) {
	ctx := context.Background()
	e.exec(t, insertRule, "r1", "u1", "n", `["AAPL","MSFT"]`, `{"news":{}}`, "daily", 0)
	e.exec(t, insertRule, "r2", "u1", "n", `["AAPL"]`, `{"news":{}}`, "daily", 0)
	at := time.Date(2026, 12, 3, 14, 57, 0, 0, time.UTC)
	err := e.store.Commit(ctx, domain.Commit{
		Alerts: []alerts.Alert{{ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "AAPL", TriggeredAt: at, DetectedAt: at,
			Text: map[string]string{"news_id": "n2", "title": "T"}}},
		Baselines: []domain.Baseline{{RuleID: "r1", Symbol: "AAPL", IDs: []string{"n1", "n2"}}, {RuleID: "r2", Symbol: "AAPL"}},
		Seen:      []domain.Mark{{RuleID: "r1", Symbol: "AAPL", ID: "n2"}, {RuleID: "r1", Symbol: "AAPL", ID: "n3"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.store.Progress(ctx, "AAPL", []string{"r1", "r2", "r3"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]domain.Progress{
		"r1": {Taken: true, Baseline: map[string]bool{"n1": true}, Seen: map[string]bool{"n2": true, "n3": true}},
		"r2": {Taken: true, Baseline: map[string]bool{}, Seen: map[string]bool{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("progress = %+v, want %+v", got, want)
	}
	if other, err := e.store.Progress(ctx, "MSFT", []string{"r1"}); err != nil || len(other) != 0 {
		t.Errorf("MSFT progress = %v, %v; want none", other, err)
	}
	if n := e.count(t, `SELECT count(*) FROM alerts`); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
	// A second baseline for the same rule changes nothing (it is written once).
	if err := e.store.Commit(ctx, domain.Commit{Baselines: []domain.Baseline{{RuleID: "r1", Symbol: "AAPL", IDs: []string{"n2"}}}}); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM news WHERE rule_id = 'r1' AND id = 'n2' AND baseline = FALSE`); n != 1 {
		t.Error("a repeated baseline turned a decided id back into a baseline id")
	}
}

// A rule deleted before the commit leaves no row behind, and the commit does not fail.
func testCommitSkipsDeletedRules(t *testing.T, e env) {
	at := time.Date(2026, 12, 3, 14, 57, 0, 0, time.UTC)
	err := e.store.Commit(context.Background(), domain.Commit{
		Alerts:    []alerts.Alert{{ID: "a1", UserID: "u1", RuleID: "gone", Symbol: "AAPL", TriggeredAt: at, DetectedAt: at}},
		Baselines: []domain.Baseline{{RuleID: "gone", Symbol: "AAPL", IDs: []string{"n1"}}},
		Seen:      []domain.Mark{{RuleID: "gone", Symbol: "AAPL", ID: "n2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT (SELECT count(*) FROM alerts) + (SELECT count(*) FROM news)`); n != 0 {
		t.Errorf("%d rows of a deleted rule, want 0", n)
	}
}

// commitOf is one news step of rule r1 on AAPL: an empty baseline, a baseline id and a decided id.
func commitOf() domain.Commit {
	return domain.Commit{
		Baselines: []domain.Baseline{{RuleID: "r1", Symbol: "AAPL", IDs: []string{"n1"}}},
		Seen:      []domain.Mark{{RuleID: "r1", Symbol: "AAPL", ID: "n2"}},
	}
}

// A rule deleted between Progress and Commit: the commit returns nil and writes no row.
func testCommitSkipsDeletedRule(t *testing.T, e env) {
	ctx := context.Background()
	e.exec(t, insertRule, "r1", "u1", "n", `["AAPL"]`, `{"news":{}}`, "daily", 0)
	if _, err := e.store.Progress(ctx, "AAPL", []string{"r1"}); err != nil {
		t.Fatal(err)
	}
	e.exec(t, `DELETE FROM rules WHERE id = ?`, "r1")
	if err := e.store.Commit(ctx, commitOf()); err != nil {
		t.Fatalf("commit after delete: %v", err)
	}
	if n := e.count(t, `SELECT count(*) FROM news`); n != 0 {
		t.Errorf("%d news rows of a deleted rule, want 0", n)
	}
}

// The delete holds its lock while the commit writes the rule's rows: the commit waits, then
// skips them, its alert included, and returns nil (no foreign-key error).
func testCommitRacesDelete(t *testing.T, e env) {
	ctx := context.Background()
	e.exec(t, insertRule, "r1", "u1", "n", `["AAPL"]`, `{"news":{}}`, "daily", 0)
	tx, err := e.write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, e.a.Rebind(`DELETE FROM rules WHERE id = ?`), "r1"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	c := commitOf()
	at := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	c.Alerts = []alerts.Alert{{ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "AAPL", TriggeredAt: at, DetectedAt: at}}
	go func() { done <- e.store.Commit(ctx, c) }()
	deadline := time.Now().Add(10 * time.Second)
	for !e.a.Blocked(e.read) {
		if time.Now().After(deadline) {
			t.Fatal("the commit never waited on the delete's lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("commit finished before the delete committed: %v", err)
	default:
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("commit racing a delete: %v", err)
	}
	if n := e.count(t, `SELECT (SELECT count(*) FROM alerts) + (SELECT count(*) FROM news)`); n != 0 {
		t.Errorf("%d rows of a deleted rule, want 0", n)
	}
}
