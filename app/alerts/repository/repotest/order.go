package repotest

import (
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"td-alerts/app/alerts/domain"
)

// before orders alerts as List does: by detected_at, then by id.
func before(x, y domain.Alert) bool {
	if !x.DetectedAt.Equal(y.DetectedAt) {
		return x.DetectedAt.Before(y.DetectedAt)
	}
	return x.ID < y.ID
}

// A transaction that inserts alerts waits for one that inserted earlier and is
// still open, and then stores a detected_at no lower than the earlier one's, though
// its own stamp is older.
func testInsertWaitsForAnEarlierCommitter(t *testing.T, open Opener, a Adapter) {
	ctx := t.Context()
	write, read, _ := open(t)
	addRule(t, write, a, "r1", "u1", "EVAL:A", "stream")
	base := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	alert := func(id string, stamp time.Time) domain.Alert {
		return domain.Alert{ID: id, UserID: "u1", RuleID: "r1", Symbol: "EVAL:A", DetectedAt: stamp}
	}

	first, err := write.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback() }()
	if err := a.Insert(ctx, first, alert("first", base.Add(2*time.Second))); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() { second <- insertTx(ctx, write, a, alert("second", base)) }()
	for deadline := time.Now().Add(10 * time.Second); !a.Blocked(read); time.Sleep(10 * time.Millisecond) {
		select {
		case err := <-second:
			t.Fatalf("the second insert finished while the first transaction was open: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the second insert neither waits nor finishes")
		}
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}

	got, err := a.NewStore(read).List(ctx, "u1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"first", "second"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("ids = %v, want %v", ids(got), want)
	}
	if got[1].DetectedAt.Before(got[0].DetectedAt) {
		t.Errorf("second detected_at %v is before the first's %v", got[1].DetectedAt, got[0].DetectedAt)
	}
}

// Two committers insert at once while a client polls with since = the last
// detected_at it saw: it sees every alert, in a stable order.
func testConcurrentInsertsKeepSinceOrder(t *testing.T, open Opener, a Adapter) {
	const writers, each = 2, 200
	ctx := t.Context()
	write, read, _ := open(t)
	addRule(t, write, a, "r1", "u1", "EVAL:A", "stream")
	base := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

	// Stamps are taken before the transaction starts, as the workers do, so a
	// committer can carry an older stamp than one that committed before it.
	var clock atomic.Int64
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				stamp := base.Add(time.Duration(clock.Add(1)) * time.Microsecond)
				alert := domain.Alert{ID: fmt.Sprintf("w%d-%03d", w, i), UserID: "u1", RuleID: "r1", Symbol: "EVAL:A", DetectedAt: stamp}
				if err := insertTx(ctx, write, a, alert); err != nil {
					errs <- fmt.Errorf("insert %s: %w", alert.ID, err)
					return
				}
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()

	store := a.NewStore(read)
	seen := map[string]time.Time{}
	var since time.Time
	polls := 0
	for finished := false; !finished; {
		select {
		case <-done:
			finished = true // one more poll sees the last commits
		default:
		}
		got, err := store.List(ctx, "u1", since)
		if err != nil {
			t.Fatal(err)
		}
		polls++
		for i, al := range got {
			if i > 0 && !before(got[i-1], al) {
				t.Fatalf("poll since %v: %s (%v) does not follow %s (%v)", since, al.ID, al.DetectedAt, got[i-1].ID, got[i-1].DetectedAt)
			}
			if prev, ok := seen[al.ID]; ok && !prev.Equal(al.DetectedAt) {
				t.Fatalf("alert %s detected_at changed from %v to %v", al.ID, prev, al.DetectedAt)
			}
			seen[al.ID] = al.DetectedAt
		}
		if len(got) > 0 {
			since = got[len(got)-1].DetectedAt
		}
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if len(seen) != writers*each {
		t.Errorf("the poller saw %d alerts in %d polls, want %d", len(seen), polls, writers*each)
	}
}

// since is exact to the nanosecond against detected_at stored truncated to the
// microsecond; triggered_at keeps its nanoseconds.
func testMicrosecondBoundary(t *testing.T, open Opener, a Adapter) {
	ctx := t.Context()
	write, read, _ := open(t)
	addRule(t, write, a, "r1", "u1", "EVAL:A", "stream")
	at := time.Date(2026, 12, 12, 15, 4, 10, 12_345_000, time.UTC)
	triggered := time.Date(2026, 12, 12, 15, 4, 9, 123_456_789, time.UTC)
	commit(t, write, a,
		domain.Alert{ID: "at", UserID: "u1", RuleID: "r1", Symbol: "EVAL:A", TriggeredAt: triggered, DetectedAt: at.Add(999)},
		domain.Alert{ID: "next", UserID: "u1", RuleID: "r1", Symbol: "EVAL:A", TriggeredAt: triggered, DetectedAt: at.Add(time.Microsecond)},
	)
	store := a.NewStore(read)

	all, err := store.List(ctx, "u1", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || !all[0].DetectedAt.Equal(at) || !all[1].DetectedAt.Equal(at.Add(time.Microsecond)) {
		t.Fatalf("listed %+v, want detected_at %v and %v", all, at, at.Add(time.Microsecond))
	}
	for _, al := range all {
		if !al.TriggeredAt.Equal(triggered) {
			t.Errorf("alert %s triggered_at = %v, want %v", al.ID, al.TriggeredAt, triggered)
		}
	}

	tests := []struct {
		name  string
		since time.Time
		want  []string
	}{
		{"an alert at since exactly is included", at, []string{"at", "next"}},
		{"one nanosecond past it excludes it", at.Add(1), []string{"next"}},
		{"one microsecond later is included", at.Add(time.Microsecond), []string{"next"}},
		{"one nanosecond past the last excludes it", at.Add(time.Microsecond + 1), []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.List(ctx, "u1", tt.since)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(ids(got), tt.want) {
				t.Errorf("ids = %v, want %v", ids(got), tt.want)
			}
		})
	}
}
