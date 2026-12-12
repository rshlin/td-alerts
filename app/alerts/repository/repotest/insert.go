package repotest

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
)

func testInsertRoundTrip(t *testing.T, open Opener, a Adapter) {
	ctx := t.Context()
	write, read, _ := open(t)
	addRule(t, write, a, "r1", "u1", "EVAL:A", "stream")
	want := domain.Alert{
		ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "EVAL:A",
		TriggeredAt: time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC),
		DetectedAt:  time.Date(2026, 12, 12, 15, 4, 10, 12_345_000, time.UTC),
		Values:      map[condition.OperandKey]float64{"price": 1.0852},
	}
	orphan := domain.Alert{ID: "a2", UserID: "u1", RuleID: "deleted", Symbol: "EVAL:A"}

	in := want
	in.DetectedAt = want.DetectedAt.Add(678) // nanoseconds are cut to microseconds
	commit(t, write, a, in, orphan)

	rows, err := read.QueryContext(ctx, `SELECT alert_id, user_id, rule_id, symbol, triggered_at, detected_at, "values" FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []domain.Alert
	for rows.Next() {
		var al domain.Alert
		var triggered, detected int64
		var values string
		if err := rows.Scan(&al.ID, &al.UserID, &al.RuleID, &al.Symbol, &triggered, &detected, &values); err != nil {
			t.Fatal(err)
		}
		al.TriggeredAt, al.DetectedAt = time.Unix(0, triggered).UTC(), time.Unix(0, detected).UTC()
		if err := json.Unmarshal([]byte(values), &al.Values); err != nil {
			t.Fatal(err)
		}
		got = append(got, al)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []domain.Alert{want}) {
		t.Errorf("stored = %+v, want only %+v", got, want)
	}
}

func testInsertKeepsDetectedAtInCommitOrder(t *testing.T, open Opener, a Adapter) {
	ctx := t.Context()
	write, read, _ := open(t)
	addRule(t, write, a, "r1", "u1", "EVAL:A", "stream")
	base := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	alert := func(id string, stamp time.Time) domain.Alert {
		return domain.Alert{ID: id, UserID: "u1", RuleID: "r1", Symbol: "EVAL:A", DetectedAt: stamp}
	}
	store := a.NewStore(read)
	commit(t, write, a, alert("later-stamp", base.Add(2*time.Second))) // committed first
	polled, err := store.List(ctx, "u1", time.Time{})
	if err != nil || len(polled) != 1 {
		t.Fatalf("first poll = %v, %v", polled, err)
	}
	since := polled[0].DetectedAt
	commit(t, write, a, alert("earlier-stamp", base)) // stamped earlier, committed later
	got, err := store.List(ctx, "u1", since)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !slices.ContainsFunc(got, func(a domain.Alert) bool { return a.ID == "earlier-stamp" }) {
		t.Fatalf("poll since %v = %+v, want both alerts", since, got)
	}
	for _, al := range got {
		if al.DetectedAt.Before(since) {
			t.Errorf("alert %s detected_at %v is before the earlier commit's %v", al.ID, al.DetectedAt, since)
		}
	}
}
