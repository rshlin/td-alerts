package sqlite_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/news/domain"
	newslite "td-alerts/app/news/repository/sqlite"
	"td-alerts/app/platform/sqlite"
	rules "td-alerts/app/rules/domain"
)

func open(t *testing.T) (*sqlite.DB, *newslite.Store) {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, newslite.NewStore(db.Write, db.Read)
}

func exec(t *testing.T, db *sqlite.DB, query string) {
	t.Helper()
	if _, err := db.Write.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, db *sqlite.DB, query string) (n int) {
	t.Helper()
	if err := db.Read.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDailyRulesCarryTheCreationTime(t *testing.T) {
	db, store := open(t)
	created := time.Date(2026, 12, 3, 12, 0, 0, 123, time.UTC)
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES ('d1', 'u1', 'n', '["AAPL"]', '{"news":{}}', 'daily', ?)`, created.UnixNano()); err != nil {
		t.Fatal(err)
	}
	exec(t, db, `INSERT INTO rules VALUES ('s1', 'u1', 'n', '["EVAL:A"]', '{}', 'stream', 0)`)
	got, err := store.DailyRules(context.Background())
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
func TestCommitAndProgress(t *testing.T) {
	db, store := open(t)
	ctx := context.Background()
	exec(t, db, `INSERT INTO rules VALUES ('r1', 'u1', 'n', '["AAPL","MSFT"]', '{"news":{}}', 'daily', 0)`)
	exec(t, db, `INSERT INTO rules VALUES ('r2', 'u1', 'n', '["AAPL"]', '{"news":{}}', 'daily', 0)`)
	at := time.Date(2026, 12, 3, 14, 57, 0, 0, time.UTC)
	err := store.Commit(ctx, domain.Commit{
		Alerts: []alerts.Alert{{ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "AAPL", TriggeredAt: at, DetectedAt: at,
			Text: map[string]string{"news_id": "n2", "title": "T"}}},
		Baselines: []domain.Baseline{{RuleID: "r1", Symbol: "AAPL", IDs: []string{"n1", "n2"}}, {RuleID: "r2", Symbol: "AAPL"}},
		Seen:      []domain.Mark{{RuleID: "r1", Symbol: "AAPL", ID: "n2"}, {RuleID: "r1", Symbol: "AAPL", ID: "n3"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Progress(ctx, "AAPL", []string{"r1", "r2", "r3"})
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
	if other, err := store.Progress(ctx, "MSFT", []string{"r1"}); err != nil || len(other) != 0 {
		t.Errorf("MSFT progress = %v, %v; want none", other, err)
	}
	if n := count(t, db, `SELECT count(*) FROM alerts`); n != 1 {
		t.Errorf("%d alerts, want 1", n)
	}
	// A second baseline for the same rule changes nothing (it is written once).
	if err := store.Commit(ctx, domain.Commit{Baselines: []domain.Baseline{{RuleID: "r1", Symbol: "AAPL", IDs: []string{"n2"}}}}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT count(*) FROM news WHERE rule_id = 'r1' AND id = 'n2' AND baseline = 0`); n != 1 {
		t.Error("a repeated baseline turned a decided id back into a baseline id")
	}
}

// A rule deleted before the commit leaves no row behind, and the commit does not fail.
func TestCommitSkipsDeletedRules(t *testing.T) {
	db, store := open(t)
	at := time.Date(2026, 12, 3, 14, 57, 0, 0, time.UTC)
	err := store.Commit(context.Background(), domain.Commit{
		Alerts:    []alerts.Alert{{ID: "a1", UserID: "u1", RuleID: "gone", Symbol: "AAPL", TriggeredAt: at, DetectedAt: at}},
		Baselines: []domain.Baseline{{RuleID: "gone", Symbol: "AAPL", IDs: []string{"n1"}}},
		Seen:      []domain.Mark{{RuleID: "gone", Symbol: "AAPL", ID: "n2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, `SELECT (SELECT count(*) FROM alerts) + (SELECT count(*) FROM news)`); n != 0 {
		t.Errorf("%d rows of a deleted rule, want 0", n)
	}
}
