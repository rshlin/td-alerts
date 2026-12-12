// Package repotest is the contract every alerts adapter passes: the SQLite and
// the Postgres adapter run the same tests from their contract_test.go. Test
// support only: import it from _test.go files.
package repotest

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
)

// Opener opens a fresh migrated database for one test. reopen closes it and opens
// the same database again, as a restart does.
type Opener func(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB))

// Store is the adapter's read side.
type Store interface {
	List(ctx context.Context, userID string, since time.Time) ([]domain.Alert, error)
}

// Adapter is the adapter under test.
type Adapter struct {
	NewStore func(db *sql.DB) Store
	Insert   func(ctx context.Context, tx *sql.Tx, alerts ...domain.Alert) error
	// Rebind turns the ? placeholders of the tests' raw SQL into the adapter's.
	Rebind func(query string) string
	// Blocked reports that another session waits on a lock.
	Blocked func(db *sql.DB) bool
}

// Run runs the contract against the adapter.
func Run(t *testing.T, open Opener, a Adapter) {
	tests := []struct {
		name string
		run  func(t *testing.T, open Opener, a Adapter)
	}{
		{"InsertRoundTrip", testInsertRoundTrip},
		{"InsertKeepsDetectedAtInCommitOrder", testInsertKeepsDetectedAtInCommitOrder},
		{"InsertWaitsForAnEarlierCommitter", testInsertWaitsForAnEarlierCommitter},
		{"ConcurrentInsertsKeepSinceOrder", testConcurrentInsertsKeepSinceOrder},
		{"StoreList", testStoreList},
		{"MicrosecondBoundary", testMicrosecondBoundary},
		{"TextValuesRoundTrip", testTextValuesRoundTrip},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.run(t, open, a) })
	}
}

// addRule stores a rule, so that alerts of it are not skipped as orphans.
func addRule(t *testing.T, db *sql.DB, a Adapter, id, user, symbol, class string) {
	t.Helper()
	if _, err := db.Exec(a.Rebind(`
		INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at)
		VALUES (?, ?, 'n', ?, '{}', ?, 0)`), id, user, `["`+symbol+`"]`, class); err != nil {
		t.Fatal(err)
	}
}

// commit inserts the alerts in one transaction.
func commit(t *testing.T, db *sql.DB, a Adapter, alerts ...domain.Alert) {
	t.Helper()
	if err := insertTx(t.Context(), db, a, alerts...); err != nil {
		t.Fatal(err)
	}
}

func insertTx(ctx context.Context, db *sql.DB, a Adapter, alerts ...domain.Alert) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := a.Insert(ctx, tx, alerts...); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func ids(alerts []domain.Alert) []string {
	out := []string{}
	for _, a := range alerts {
		out = append(out, a.ID)
	}
	return out
}

func testStoreList(t *testing.T, open Opener, a Adapter) {
	ctx := t.Context()
	write, read, _ := open(t)
	addRule(t, write, a, "r1", "u1", "EVAL:A", "stream")
	addRule(t, write, a, "r2", "u2", "EVAL:A", "stream")
	base := time.Date(2026, 12, 12, 15, 4, 10, 0, time.UTC)
	us := func(n int) time.Time { return base.Add(time.Duration(n) * time.Microsecond) }
	mk := func(id, user, rule string, detected time.Time) domain.Alert {
		return domain.Alert{
			ID: id, UserID: user, RuleID: rule, Symbol: "EVAL:A",
			TriggeredAt: base.Add(-time.Second),
			DetectedAt:  detected,
			Values:      map[condition.OperandKey]float64{"price": 1.5},
		}
	}
	// Insert never stores a detected_at below an earlier one, so the fixtures go in stamp
	// order; b and c share detected_at, so the id breaks the tie, and ids are not in order.
	commit(t, write, a,
		mk("a", "u1", "r1", us(10)),
		mk("c", "u1", "r1", us(20)),
		mk("b", "u1", "r1", us(20)),
		mk("x", "u2", "r2", us(20)),
		mk("d", "u1", "r1", us(30)),
	)
	store := a.NewStore(read)

	tests := []struct {
		name  string
		user  string
		since time.Time
		want  []string
	}{
		{"no since: oldest first, ties by id", "u1", time.Time{}, []string{"a", "b", "c", "d"}},
		{"since is inclusive to the microsecond", "u1", us(20), []string{"b", "c", "d"}},
		{"one microsecond later drops it", "u1", us(21), []string{"d"}},
		{"one microsecond earlier keeps it", "u1", us(19), []string{"b", "c", "d"}},
		{"nanoseconds past a stored value exclude it", "u1", us(30).Add(1), []string{}},
		{"other user is isolated", "u2", time.Time{}, []string{"x"}},
		{"unknown user", "nobody", time.Time{}, []string{}},
		{"year 1", "u1", time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), []string{"a", "b", "c", "d"}},
		{"year 9999", "u1", time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.List(ctx, tt.user, tt.since)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ids(got), tt.want) {
				t.Errorf("ids = %v, want %v", ids(got), tt.want)
			}
		})
	}

	got, err := store.List(ctx, "u2", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if want := mk("x", "u2", "r2", us(20)); !reflect.DeepEqual(got, []domain.Alert{want}) {
		t.Errorf("alert = %+v, want %+v", got, want)
	}
}

// Text values share the stored values object with the numbers and come back split again; a text key
// that is also an operand key is refused.
func testTextValuesRoundTrip(t *testing.T, open Opener, a Adapter) {
	ctx := t.Context()
	write, read, _ := open(t)
	addRule(t, write, a, "r1", "u1", "AAPL", "daily")
	at := time.Date(2026, 12, 12, 15, 4, 10, 0, time.UTC)
	alert := domain.Alert{
		ID: "a", UserID: "u1", RuleID: "r1", Symbol: "AAPL", TriggeredAt: at, DetectedAt: at,
		Values: map[condition.OperandKey]float64{"price": 1.5},
		Text:   map[string]string{"news_id": "20261203FL11710", "title": "Title"},
	}
	tx, err := write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	clash := alert
	clash.ID, clash.Text = "b", map[string]string{"price": "x"}
	if err := a.Insert(ctx, tx, clash); err == nil {
		t.Error("a text key equal to an operand key was stored")
	}
	if err := a.Insert(ctx, tx, alert); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := a.NewStore(read).List(ctx, "u1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Values, alert.Values) || !reflect.DeepEqual(got[0].Text, alert.Text) {
		t.Errorf("listed %+v, want values %v and text %v", got, alert.Values, alert.Text)
	}
}
