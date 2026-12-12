package worker

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"td-alerts/app/platform/secret"
	"td-alerts/app/stream/domain"
)

// fakeStream records what the feed hands over; onTick decides the answer.
type fakeStream struct {
	mu     sync.Mutex
	ticks  []domain.Tick
	forgot [][]string
	// events is "tick SYMBOL" and "resume SYMBOL" in the order they came.
	events []string
	onTick func(domain.Tick) error
}

func (s *fakeStream) OnTick(ctx context.Context, t domain.Tick) error {
	s.mu.Lock()
	s.ticks = append(s.ticks, t)
	s.events = append(s.events, "tick "+t.Symbol)
	answer := s.onTick
	s.mu.Unlock()
	if answer != nil {
		return answer(t)
	}
	return nil
}

func (s *fakeStream) Forget(_ context.Context, symbols []string) error {
	s.mu.Lock()
	s.forgot = append(s.forgot, slices.Clone(symbols))
	s.mu.Unlock()
	return nil
}

func (s *fakeStream) Resume(symbols []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sym := range symbols {
		s.events = append(s.events, "resume "+sym)
	}
}

func (s *fakeStream) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *fakeStream) got() ([]domain.Tick, [][]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ticks), slices.Clone(s.forgot)
}

type feedMetrics struct {
	fakeMetrics
	mu      sync.Mutex
	applied int
	dropped map[string]int
	age     time.Duration
}

func (m *feedMetrics) TickApplied() { m.mu.Lock(); m.applied++; m.mu.Unlock() }
func (m *feedMetrics) TickDropped(reason string) {
	m.mu.Lock()
	m.dropped[reason]++
	m.mu.Unlock()
}
func (m *feedMetrics) DataAge(d time.Duration) { m.mu.Lock(); m.age = d; m.mu.Unlock() }

func (m *feedMetrics) counts() (applied int, dropped map[string]int, age time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.applied, maps.Clone(m.dropped), m.age
}

// wantedSet is a changeable engine Wanted.
type wantedSet struct {
	mu  sync.Mutex
	set map[string]int
}

func (w *wantedSet) get() map[string]int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.set)
}

func (w *wantedSet) put(set map[string]int) {
	w.mu.Lock()
	w.set = set
	w.mu.Unlock()
}

func runFeed(t *testing.T, f *Feed) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run() after cancel = %v, want nil", err)
		}
	})
}

func subscribed(f *fakeServer, symbol string) func() bool {
	return func() bool {
		for _, r := range f.requests() {
			if r.Action == "subscribe" && slices.Contains(r.Symbols, symbol) {
				return true
			}
		}
		return false
	}
}

// TestFeedPassesEveryTickWhateverItsTimestamp: a tick of an older minute is a
// correction for the engine, so the feed hands it over like any other.
func TestFeedPassesEveryTickWhateverItsTimestamp(t *testing.T) {
	srv := newFake(t, 500, allKnown)
	st := &fakeStream{}
	met := &feedMetrics{dropped: map[string]int{}}
	now := time.Date(2026, 12, 12, 15, 2, 3, 0, time.UTC)
	f := NewFeed(fastConfig(srv.url()), secret.Secret("key"), st, func() map[string]int { return set("BTC/USD") },
		FeedDeps{Now: func() time.Time { return now }, Metrics: met})
	runFeed(t, f)
	waitFor(t, "subscribe", time.Second, func() bool { return slices.Contains(f.client.Subscribed(), "BTC/USD") })

	minute := time.Date(2026, 12, 12, 15, 2, 0, 0, time.UTC).Unix()
	srv.push(0, "BTC/USD", 1, minute)
	srv.push(0, "BTC/USD", 2, minute-60) // the previous minute's close, late
	srv.push(0, "BTC/USD", 3, minute)
	waitFor(t, "three ticks", time.Second, func() bool { ticks, _ := st.got(); return len(ticks) == 3 })

	ticks, _ := st.got()
	for i, want := range []int64{minute, minute - 60, minute} {
		if ticks[i].TS.Unix() != want || ticks[i].Price != float64(i+1) || !ticks[i].ReceivedAt.Equal(now) {
			t.Errorf("tick %d = %+v, want ts %d price %d received %s", i, ticks[i], want, i+1, now)
		}
	}
	applied, dropped, age := met.counts()
	if applied != 3 || len(dropped) != 0 || age != 3*time.Second {
		t.Errorf("applied %d dropped %v age %v, want 3, none, 3s", applied, dropped, age)
	}
}

// TestFeedCountsATickTheEngineRejects: the stream refuses an out-of-order tick
// (EVAL: rules, or an engine before corrections); the feed counts and goes on.
func TestFeedCountsATickTheEngineRejects(t *testing.T) {
	srv := newFake(t, 500, allKnown)
	st := &fakeStream{onTick: func(tk domain.Tick) error {
		if tk.Price < 0 {
			return fmt.Errorf("wrapped: %w", domain.ErrOutOfOrder)
		}
		return nil
	}}
	met := &feedMetrics{dropped: map[string]int{}}
	f := NewFeed(fastConfig(srv.url()), secret.Secret("key"), st, func() map[string]int { return set("BTC/USD") }, FeedDeps{Metrics: met})
	runFeed(t, f)
	waitFor(t, "subscribe", time.Second, func() bool { return slices.Contains(f.client.Subscribed(), "BTC/USD") })
	srv.push(0, "BTC/USD", -1, 1)
	srv.push(0, "BTC/USD", 1, 2)
	waitFor(t, "two ticks", time.Second, func() bool { ticks, _ := st.got(); return len(ticks) == 2 })
	applied, dropped, _ := met.counts()
	if applied != 1 || dropped["out_of_order"] != 1 {
		t.Errorf("applied %d dropped %v, want 1 and out_of_order 1", applied, dropped)
	}
}

// TestFeedRefreshFollowsRulesAndForgetsUnsubscribed: Refresh re-reads the
// wanted set; a symbol no longer wanted is unsubscribed and then forgotten.
func TestFeedRefreshFollowsRulesAndForgetsUnsubscribed(t *testing.T) {
	srv := newFake(t, 500, allKnown)
	st := &fakeStream{}
	w := &wantedSet{set: set("BTC/USD")}
	f := NewFeed(fastConfig(srv.url()), secret.Secret("key"), st, w.get, FeedDeps{})
	runFeed(t, f)
	waitFor(t, "BTC/USD subscribed", time.Second, subscribed(srv, "BTC/USD"))

	w.put(set("EUR/USD"))
	f.Refresh()
	waitFor(t, "EUR/USD subscribed", time.Second, subscribed(srv, "EUR/USD"))
	waitFor(t, "BTC/USD forgotten", time.Second, func() bool {
		_, forgot := st.got()
		return slices.ContainsFunc(forgot, func(s []string) bool { return slices.Equal(s, []string{"BTC/USD"}) })
	})
	srv.push(0, "BTC/USD", 1, 1) // late, after the unsubscribe: not wanted any more
	srv.push(0, "EUR/USD", 1, 1)
	waitFor(t, "EUR/USD tick", time.Second, func() bool { ticks, _ := st.got(); return len(ticks) == 1 })
	if ticks, _ := st.got(); ticks[0].Symbol != "EUR/USD" {
		t.Errorf("ticks %+v, want only EUR/USD", ticks)
	}
}

// TestFeedKeepsWantedTicksAcrossDropAndShutdown: a drop or a graceful stop is
// not an unsubscribe, so the previous tick of a wanted symbol stays (warm-up
// covers the gap).
func TestFeedKeepsWantedTicksAcrossDropAndShutdown(t *testing.T) {
	srv := newFake(t, 500, allKnown)
	st := &fakeStream{}
	f := NewFeed(fastConfig(srv.url()), secret.Secret("key"), st, func() map[string]int { return set("BTC/USD", "EUR/USD") }, FeedDeps{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	waitFor(t, "both subscribed", time.Second, func() bool { return len(f.client.Subscribed()) == 2 })
	srv.drop(true)
	waitFor(t, "both subscribed again", 2*time.Second, func() bool {
		return srv.connCount() == 2 && len(f.client.Subscribed()) == 2
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() = %v, want nil", err)
	}
	if _, forgot := st.got(); len(forgot) != 0 {
		t.Errorf("forgot %v across a drop and a shutdown, want nothing", forgot)
	}
	// Each connection's confirmed subscription is a possible gap for the warm-up.
	resumed := map[string]int{}
	for _, e := range st.log() {
		resumed[e]++
	}
	if resumed["resume BTC/USD"] != 2 || resumed["resume EUR/USD"] != 2 {
		t.Errorf("events %v, want each symbol resumed on both connections", st.log())
	}
}

// TestFeedResumesASymbolBeforeItsTicks: the stream learns of the (new)
// subscription before the first tick on it, so it can check the gap first.
func TestFeedResumesASymbolBeforeItsTicks(t *testing.T) {
	srv := newFake(t, 500, allKnown)
	st := &fakeStream{}
	f := NewFeed(fastConfig(srv.url()), secret.Secret("key"), st, func() map[string]int { return set("BTC/USD") }, FeedDeps{})
	runFeed(t, f)
	waitFor(t, "subscribe", time.Second, func() bool { return slices.Contains(f.client.Subscribed(), "BTC/USD") })
	srv.push(0, "BTC/USD", 1, 1)
	waitFor(t, "tick", time.Second, func() bool { ticks, _ := st.got(); return len(ticks) == 1 })
	if got := st.log(); !slices.Equal(got, []string{"resume BTC/USD", "tick BTC/USD"}) {
		t.Errorf("events %v", got)
	}
}

// TestFeedReadyOnlyWhileConnected: the readiness check follows the connection.
func TestFeedReadyOnlyWhileConnected(t *testing.T) {
	srv := newFake(t, 500, allKnown)
	f := NewFeed(fastConfig(srv.url()), secret.Secret("key"), &fakeStream{}, func() map[string]int { return nil }, FeedDeps{})
	if err := f.Ready(context.Background()); err == nil {
		t.Fatal("ready before Run")
	}
	runFeed(t, f)
	waitFor(t, "ready", time.Second, func() bool { return f.Ready(context.Background()) == nil })
	srv.setMute(true) // silence: the client drops the connection after cfg.Silence
	waitFor(t, "not ready", 2*time.Second, func() bool { return f.Ready(context.Background()) != nil })
}

// TestFeedStopsWithABlockedTick: OnTick gets the session context, so a stream
// that waits on it lets Run return at shutdown.
func TestFeedStopsWithABlockedTick(t *testing.T) {
	srv := newFake(t, 500, allKnown)
	entered := make(chan struct{})
	st := &blockingStream{entered: entered}
	f := NewFeed(fastConfig(srv.url()), secret.Secret("key"), st, func() map[string]int { return set("BTC/USD") }, FeedDeps{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	waitFor(t, "subscribe", time.Second, func() bool { return slices.Contains(f.client.Subscribed(), "BTC/USD") })
	srv.push(0, "BTC/USD", 1, 1)
	<-entered
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() = %v, want nil", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return with a tick blocked on ctx")
	}
}

type blockingStream struct {
	entered chan struct{}
	once    sync.Once
}

func (s *blockingStream) OnTick(ctx context.Context, _ domain.Tick) error {
	s.once.Do(func() { close(s.entered) })
	<-ctx.Done()
	return ctx.Err()
}

func (s *blockingStream) Forget(context.Context, []string) error { return nil }

func (s *blockingStream) Resume([]string) {}
