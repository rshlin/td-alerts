package repository

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
	"td-alerts/app/platform/sqlite"
)

func TestInsertRoundTrip(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES ('r1', 'u1', 'n', '["EVAL:A"]', '{}', 'stream', 0)`); err != nil {
		t.Fatal(err)
	}
	want := domain.Alert{
		ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "EVAL:A",
		TriggeredAt: time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC),
		DetectedAt:  time.Date(2026, 12, 12, 15, 4, 10, 12_345_000, time.UTC),
		Values:      map[condition.OperandKey]float64{"price": 1.0852},
	}
	orphan := domain.Alert{ID: "a2", UserID: "u1", RuleID: "deleted", Symbol: "EVAL:A"}

	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := want
	in.DetectedAt = want.DetectedAt.Add(678) // nanoseconds are cut to microseconds
	if err := Insert(ctx, tx, in, orphan); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	rows, err := db.Read.Query(`SELECT alert_id, user_id, rule_id, symbol, triggered_at, detected_at, "values" FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []domain.Alert
	for rows.Next() {
		var a domain.Alert
		var triggered, detected int64
		var values string
		if err := rows.Scan(&a.ID, &a.UserID, &a.RuleID, &a.Symbol, &triggered, &detected, &values); err != nil {
			t.Fatal(err)
		}
		a.TriggeredAt, a.DetectedAt = time.Unix(0, triggered).UTC(), time.Unix(0, detected).UTC()
		if err := json.Unmarshal([]byte(values), &a.Values); err != nil {
			t.Fatal(err)
		}
		got = append(got, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []domain.Alert{want}) {
		t.Errorf("stored = %+v, want only %+v", got, want)
	}
}

func TestInsertKeepsDetectedAtInCommitOrder(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES ('r1', 'u1', 'n', '["EVAL:A"]', '{}', 'stream', 0)`); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	commit := func(id string, stamp time.Time) {
		t.Helper()
		tx, err := db.Write.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := Insert(ctx, tx, domain.Alert{ID: id, UserID: "u1", RuleID: "r1", Symbol: "EVAL:A", DetectedAt: stamp}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	store := NewStore(db.Read)
	commit("later-stamp", base.Add(2*time.Second)) // committed first
	polled, err := store.List(ctx, "u1", time.Time{})
	if err != nil || len(polled) != 1 {
		t.Fatalf("first poll = %v, %v", polled, err)
	}
	since := polled[0].DetectedAt
	commit("earlier-stamp", base) // stamped earlier, committed later
	got, err := store.List(ctx, "u1", since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.ContainsFunc(got, func(a domain.Alert) bool { return a.ID == "earlier-stamp" }) {
		t.Fatalf("poll since %v = %+v, want both alerts", since, got)
	}
	for _, a := range got {
		if a.DetectedAt.Before(since) {
			t.Errorf("alert %s detected_at %v is before the earlier commit's %v", a.ID, a.DetectedAt, since)
		}
	}
}
