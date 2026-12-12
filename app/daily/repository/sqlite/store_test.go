package sqlite_test

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/daily/domain"
	dailylite "td-alerts/app/daily/repository/sqlite"
	"td-alerts/app/platform/sqlite"
	rules "td-alerts/app/rules/domain"
)

func open(t *testing.T) (*sqlite.DB, *dailylite.Store) {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, dailylite.NewStore(db.Write, db.Read)
}

func exec(t *testing.T, db *sqlite.DB, query string) {
	t.Helper()
	if _, err := db.Write.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, db *sqlite.DB, table string) (n int) {
	t.Helper()
	if err := db.Read.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDailyRulesListsOnlyDailyRules(t *testing.T) {
	db, store := open(t)
	exec(t, db, `INSERT INTO rules VALUES ('d2', 'u2', 'n', '["MSFT"]', '{"b":1}', 'daily', 2)`)
	exec(t, db, `INSERT INTO rules VALUES ('s1', 'u1', 'n', '["EVAL:A"]', '{}', 'stream', 0)`)
	exec(t, db, `INSERT INTO rules VALUES ('d1', 'u1', 'n', '["AAPL","BTC/USD"]', '{"a":1}', 'daily', 1)`)
	got, err := store.DailyRules(context.Background())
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
func TestCommitAndProgress(t *testing.T) {
	ctx := context.Background()
	db, store := open(t)
	exec(t, db, `INSERT INTO rules VALUES ('r1', 'u1', 'n', '["AAPL"]', '{}', 'daily', 0)`)
	exec(t, db, `INSERT INTO rules VALUES ('r2', 'u1', 'n', '["AAPL"]', '{}', 'daily', 0)`)
	d1 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	d2 := d1.AddDate(0, 0, 1)
	now := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)

	err := store.Commit(ctx, domain.Commit{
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
	got, err := store.Progress(ctx, "AAPL", []string{"r1", "r2", "r3"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]domain.Progress{"r1": {Active: true, Cursor: d1}, "r2": {Cursor: d1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("progress = %+v, want %+v", got, want)
	}

	// The cursor moves; r2 is deleted before its rows are written.
	exec(t, db, `DELETE FROM rules WHERE id = 'r2'`)
	err = store.Commit(ctx, domain.Commit{
		Alerts:  []alerts.Alert{{ID: "a2", UserID: "u1", RuleID: "r2", Symbol: "AAPL", TriggeredAt: d2, DetectedAt: now}},
		States:  []rules.RuleState{{RuleID: "r1", Symbol: "AAPL", Active: false}, {RuleID: "r2", Symbol: "AAPL", Active: true}},
		Cursors: []domain.Cursor{{RuleID: "r1", Symbol: "AAPL", Date: d2}, {RuleID: "r2", Symbol: "AAPL", Date: d2}},
	})
	if err != nil {
		t.Fatalf("commit with a deleted rule: %v", err)
	}
	got, err = store.Progress(ctx, "AAPL", []string{"r1", "r2"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]domain.Progress{"r1": {Cursor: d2}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("progress = %+v, want %+v", got, want)
	}
	if n := count(t, db, "alerts"); n != 1 {
		t.Errorf("%d alerts, want 1 (the deleted rule's alert is skipped)", n)
	}
	if n := count(t, db, "daily_cursors"); n != 2 {
		t.Errorf("%d cursors, want 2", n)
	}
}

func TestProgressOfNoRules(t *testing.T) {
	_, store := open(t)
	got, err := store.Progress(context.Background(), "AAPL", nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("progress = %v, %v", got, err)
	}
}
