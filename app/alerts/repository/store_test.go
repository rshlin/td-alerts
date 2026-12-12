package repository

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
	"td-alerts/app/platform/sqlite"
)

func ids(alerts []domain.Alert) []string {
	out := []string{}
	for _, a := range alerts {
		out = append(out, a.ID)
	}
	return out
}

func TestStoreList(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, r := range []string{"r1", "r2"} {
		if _, err := db.Write.Exec(`INSERT INTO rules VALUES (?, ?, 'n', '["EVAL:A"]', '{}', 'stream', 0)`, r, "u"+r[1:]); err != nil {
			t.Fatal(err)
		}
	}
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
	all := []domain.Alert{
		mk("a", "u1", "r1", us(10)),
		mk("c", "u1", "r1", us(20)),
		mk("b", "u1", "r1", us(20)),
		mk("x", "u2", "r2", us(20)),
		mk("d", "u1", "r1", us(30)),
	}
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Insert(ctx, tx, all...); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	store := NewStore(db.Read)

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
func TestTextValuesRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES ('r1', 'u1', 'n', '["AAPL"]', '{}', 'daily', 0)`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 12, 15, 4, 10, 0, time.UTC)
	a := domain.Alert{
		ID: "a", UserID: "u1", RuleID: "r1", Symbol: "AAPL", TriggeredAt: at, DetectedAt: at,
		Values: map[condition.OperandKey]float64{"price": 1.5},
		Text:   map[string]string{"news_id": "20261203FL11710", "title": "Title"},
	}
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	clash := a
	clash.ID, clash.Text = "b", map[string]string{"price": "x"}
	if err := Insert(ctx, tx, clash); err == nil {
		t.Error("a text key equal to an operand key was stored")
	}
	if err := Insert(ctx, tx, a); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := NewStore(db.Read).List(ctx, "u1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Values, a.Values) || !reflect.DeepEqual(got[0].Text, a.Text) {
		t.Errorf("listed %+v, want values %v and text %v", got, a.Values, a.Text)
	}
}
