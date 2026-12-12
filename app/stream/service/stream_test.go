package service_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"td-alerts/app/platform/apperr"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// fakeStore records committed steps and fails when err is set.
type fakeStore struct {
	mu    sync.Mutex
	steps []domain.Step
	err   error
}

func (f *fakeStore) Commit(_ context.Context, step domain.Step) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.steps = append(f.steps, step)
	return nil
}

func (f *fakeStore) committed() []domain.Step {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.steps)
}

type fatals struct {
	mu   sync.Mutex
	errs []error
}

func (f *fatals) record(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs = append(f.errs, err)
}

func (f *fatals) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.errs)
}

func newStream(t *testing.T) (*service.Stream, *service.Engine, *fakeStore, *fatals) {
	t.Helper()
	e := newEngine(t, service.DefaultConfig())
	store := &fakeStore{}
	f := &fatals{}
	return service.NewStream(service.DefaultConfig(), e, store, f.record), e, store, f
}

const live = "BTC/USD"

func TestIngestCommitsBeforeReturning(t *testing.T) {
	s, e, store, f := newStream(t)
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), sym))
	n, err := s.Ingest(context.Background(), []domain.Tick{tk(sym, 0, 99), tk(sym, 1, 101)})
	if err != nil || n != 2 {
		t.Fatalf("Ingest = %d, %v", n, err)
	}
	steps := store.committed()
	if len(steps) != 1 || !slices.Equal(fired(steps[0]), []string{"r1@" + sym}) {
		t.Fatalf("committed %+v, want one step with the alert", steps)
	}
	if f.count() != 0 {
		t.Fatal("fatal called")
	}
}

func TestIngestOrderErrorCommitsNothing(t *testing.T) {
	s, _, store, f := newStream(t)
	_, err := s.Ingest(context.Background(), []domain.Tick{tk(sym, 5, 1), tk(sym, 4, 1)})
	if _, ok := errors.AsType[*service.OrderError](err); !ok || !errors.Is(err, apperr.Invalid) {
		t.Fatalf("err = %v, want an invalid OrderError", err)
	}
	if len(store.committed()) != 0 || f.count() != 0 {
		t.Fatalf("committed %d steps, %d fatals", len(store.committed()), f.count())
	}
	// Nothing was applied: an earlier tick is still accepted.
	if _, err := s.Ingest(context.Background(), []domain.Tick{tk(sym, 1, 1)}); err != nil {
		t.Fatal(err)
	}
}

func TestFailedCommitIsFatalAndRefusesLaterCalls(t *testing.T) {
	s, _, store, f := newStream(t)
	store.err = errors.New("disk full")
	ctx := context.Background()
	if _, err := s.Ingest(ctx, []domain.Tick{tk(sym, 0, 1)}); err == nil {
		t.Fatal("Ingest succeeded on a failed commit")
	}
	if f.count() != 1 {
		t.Fatalf("fatal called %d times, want 1", f.count())
	}
	store.err = nil
	for name, call := range map[string]func() error{
		"Ingest": func() error { _, err := s.Ingest(ctx, []domain.Tick{tk(sym, 1, 1)}); return err },
		"OnTick": func() error { return s.OnTick(ctx, tk(live, 1, 1)) },
		"Forget": func() error { return s.Forget(ctx, []string{live}) },
		"Flush":  func() error { return s.Flush(ctx) },
	} {
		if err := call(); err == nil {
			t.Errorf("%s after a failed commit succeeded", name)
		}
	}
	if len(store.committed()) != 0 || f.count() != 1 {
		t.Fatalf("committed %d steps and %d fatals after the failure", len(store.committed()), f.count())
	}
}

func TestLiveTicksWaitForFlushTransitionsDoNot(t *testing.T) {
	s, e, store, _ := newStream(t)
	ctx := context.Background()
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), live))

	for i, p := range []float64{90, 91, 92} {
		if err := s.OnTick(ctx, tk(live, float64(i*30), p)); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(store.committed()); n != 0 {
		t.Fatalf("%d commits for ticks without a transition, want none before the flush", n)
	}

	// A transition commits at once, after the pending ticks, in order.
	if err := s.OnTick(ctx, tk(live, 120, 101)); err != nil {
		t.Fatal(err)
	}
	steps := store.committed()
	if len(steps) != 2 {
		t.Fatalf("%d commits, want the pending ticks then the transition", len(steps))
	}
	pend := steps[0]
	if len(pend.Alerts)+len(pend.RuleStates) != 0 || len(pend.Symbols) != 1 || pend.Symbols[0].LastPrice != 92 {
		t.Fatalf("pending step %+v: want only the last tick (92)", pend)
	}
	// Merged: one row per candle start, the newest version.
	starts := map[string]bool{}
	for _, c := range pend.Bars {
		k := c.Interval + c.Bar.Start.String()
		if starts[k] {
			t.Fatalf("candle %s twice in the merged step", k)
		}
		starts[k] = true
	}
	if !slices.Equal(fired(steps[1]), []string{"r1@" + live}) {
		t.Fatalf("second commit %+v, want the alert", steps[1])
	}

	// Without a transition the tick waits for Flush.
	if err := s.OnTick(ctx, tk(live, 130, 102)); err != nil {
		t.Fatal(err)
	}
	if len(store.committed()) != 2 {
		t.Fatal("tick without a transition committed before the flush")
	}
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if steps := store.committed(); len(steps) != 3 || steps[2].Symbols[0].LastPrice != 102 {
		t.Fatalf("flush committed %+v", steps[len(steps)-1])
	}
	if err := s.Flush(ctx); err != nil || len(store.committed()) != 3 {
		t.Fatalf("empty flush: %v, %d commits", err, len(store.committed()))
	}
}

func TestLiveOlderTickAndCancelledContext(t *testing.T) {
	s, _, store, f := newStream(t)
	ctx := context.Background()
	if err := s.OnTick(ctx, tk(live, 10, 1)); err != nil {
		t.Fatal(err)
	}
	// An older tick of the same minute is its newest price, at the last tick's time.
	if err := s.OnTick(ctx, tk(live, 5, 2)); err != nil {
		t.Fatalf("err = %v, want none for a live tick", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.OnTick(cancelled, tk(live, 20, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if steps := store.committed(); len(steps) != 1 || steps[0].Symbols[0].LastTick != t0.Add(10*time.Second) ||
		steps[0].Symbols[0].LastPrice != 2 {
		t.Fatalf("committed %+v, want the last tick at 10 s with price 2", steps)
	}
	if f.count() != 0 {
		t.Fatal("fatal was called")
	}
}

func TestForgetCommitsAtOnceAfterPending(t *testing.T) {
	s, _, store, _ := newStream(t)
	ctx := context.Background()
	if err := s.OnTick(ctx, tk(live, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.Forget(ctx, []string{live}); err != nil {
		t.Fatal(err)
	}
	steps := store.committed()
	if len(steps) != 2 || len(steps[0].Symbols) != 1 || !slices.Equal(steps[1].Forget, []string{live}) {
		t.Fatalf("committed %+v, want the pending tick then the Forget", steps)
	}
}

func TestRunFlushesPeriodicallyAndOnStop(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	store := &fakeStore{}
	cfg := service.DefaultConfig()
	cfg.FlushInterval = 10 * time.Millisecond
	s := service.NewStream(cfg, e, store, func(error) { t.Error("fatal") })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()

	if err := s.OnTick(ctx, tk(live, 0, 1)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(store.committed()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no periodic flush")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// On stop the last pending tick is flushed. Stop the ticker first by
	// cancelling, with a tick still pending.
	if err := s.OnTick(ctx, tk(live, 1, 2)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	steps := store.committed()
	if last := steps[len(steps)-1]; last.Symbols[0].LastPrice != 2 {
		t.Fatalf("last commit %+v, want the tick at price 2", last)
	}
}

func TestChangeIsNotCancelledByTheClient(t *testing.T) {
	s, _, _, _ := newStream(t)
	ctx, cancel := context.WithCancel(context.Background())
	err := s.Change(ctx, rules.Change{Kind: rules.ChangeCreate, Rule: streamRule("r1", cmp(price, "gt", val(1)), live)},
		func(ctx context.Context) error {
			cancel() // the client goes away while the row is written
			return ctx.Err()
		})
	if err != nil {
		t.Fatalf("Change = %v, want the write to finish without the client", err)
	}
}

type fakeMetrics struct{ latencies []time.Duration }

func (m *fakeMetrics) AlertLatency(d time.Duration) { m.latencies = append(m.latencies, d) }

func TestCommittedAlertRecordsLatency(t *testing.T) {
	s, e, _, _ := newStream(t)
	m := &fakeMetrics{}
	s.WithMetrics(m)
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), sym))
	if _, err := s.Ingest(context.Background(), []domain.Tick{tk(sym, 0, 99), tk(sym, 1, 101)}); err != nil {
		t.Fatal(err)
	}
	// detected_at is `detected`; the firing tick was received at t0 + 1 s + 1 s.
	if want := detected.Sub(t0.Add(2 * time.Second)); len(m.latencies) != 1 || m.latencies[0] != want {
		t.Fatalf("latencies = %v, want one of %v", m.latencies, want)
	}
	// A commit without alerts records nothing.
	if _, err := s.Ingest(context.Background(), []domain.Tick{tk(sym, 2, 102)}); err != nil {
		t.Fatal(err)
	}
	if len(m.latencies) != 1 {
		t.Fatalf("latencies = %v after a step without alerts", m.latencies)
	}
}
