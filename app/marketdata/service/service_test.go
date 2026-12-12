package service_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"td-alerts/app/marketdata/domain"
	"td-alerts/app/marketdata/service"
)

// fakeFetcher answers from a script and counts calls.
type fakeFetcher struct {
	calls   atomic.Int64
	mu      sync.Mutex
	script  []error // consumed one per call; nil entry or exhausted script means success
	gate    chan struct{}
	credits domain.Credits
}

func (f *fakeFetcher) Fetch(ctx context.Context, req domain.Request) (domain.Response, error) {
	f.calls.Add(1)
	if f.gate != nil {
		select {
		case <-f.gate:
		case <-ctx.Done():
			return domain.Response{}, ctx.Err()
		}
	}
	f.mu.Lock()
	var err error
	if len(f.script) > 0 {
		err, f.script = f.script[0], f.script[1:]
	}
	f.mu.Unlock()
	if err != nil {
		return domain.Response{}, err
	}
	c := f.credits
	if c == (domain.Credits{}) {
		c = domain.NoCredits
	}
	return domain.Response{Body: []byte(req.Endpoint), Credits: c}, nil
}

func newService(t *testing.T, budget int, f service.Fetcher, fc *fakeClock) *service.Service {
	t.Helper()
	cfg := service.DefaultConfig()
	cfg.CreditsPerMinute = budget
	cfg.BackgroundReserve = 0
	clock := fc.clock()
	s, err := service.New(cfg, f, service.Options{
		Clock: &clock,
		Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func req(endpoint, symbol string, p domain.Priority) domain.Request {
	return domain.Request{Endpoint: endpoint, Params: map[string]string{"symbol": symbol}, Priority: p}
}

func TestDefaultConfigWiring(t *testing.T) {
	cfg := service.DefaultConfig()
	if cfg.CreditsPerMinute != 610 || cfg.Reserve() != 61 {
		t.Fatalf("defaults: %d credits, reserve %d", cfg.CreditsPerMinute, cfg.Reserve())
	}
	fc := newFakeClock()
	clock := fc.clock()
	s, err := service.New(cfg, &fakeFetcher{}, service.Options{Clock: &clock})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Limiter().Remaining(); got != 610 {
		t.Fatalf("remaining %d", got)
	}
}

func TestConfigValidateReportsEveryProblem(t *testing.T) {
	cfg := service.Config{CreditsPerMinute: 0, BackgroundReserve: 1.5, MaxAttempts: 0}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"CREDITS_PER_MINUTE", "BACKGROUND_RESERVE", "MAX_ATTEMPTS"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing from %q", want, err)
		}
	}
}

func TestIdenticalRequestsAreCoalesced(t *testing.T) {
	f := &fakeFetcher{gate: make(chan struct{})}
	s := newService(t, 5, f, newFakeClock())
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := s.Get(context.Background(), req("time_series", "AAPL", domain.Daily)); err != nil {
				t.Error(err)
			}
		})
	}
	eventually(t, "the call", func() bool { return f.calls.Load() == 1 })
	time.Sleep(10 * time.Millisecond)
	close(f.gate)
	wg.Wait()
	if f.calls.Load() != 1 {
		t.Fatalf("%d calls, want 1", f.calls.Load())
	}
	// A different symbol is a different call.
	if _, err := s.Get(context.Background(), req("time_series", "MSFT", domain.Daily)); err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 2 {
		t.Fatalf("%d calls, want 2", f.calls.Load())
	}
}

func TestLeaderCancelDoesNotFailFollowers(t *testing.T) {
	f := &fakeFetcher{gate: make(chan struct{})}
	s := newService(t, 5, f, newFakeClock())
	lctx, cancel := context.WithCancel(context.Background())
	lead := make(chan error, 1)
	go func() { _, err := s.Get(lctx, req("quote", "AAPL", domain.Daily)); lead <- err }()
	eventually(t, "call", func() bool { return f.calls.Load() == 1 })
	follow := make(chan error, 1)
	go func() { _, err := s.Get(context.Background(), req("quote", "AAPL", domain.Daily)); follow <- err }()
	eventually(t, "follower joined", func() bool { return s.Waiters(req("quote", "AAPL", domain.Daily)) == 2 })
	cancel()
	if err := <-lead; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader: %v", err)
	}
	close(f.gate)
	if err := <-follow; err != nil {
		t.Fatalf("follower: %v", err)
	}
}

func TestCancelledCallerStopsWaitingForCredits(t *testing.T) {
	fc := newFakeClock()
	f := &fakeFetcher{}
	s := newService(t, 1, f, fc)
	if _, err := s.Get(context.Background(), req("quote", "A", domain.Daily)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { _, err := s.Get(ctx, req("quote", "B", domain.Daily)); errc <- err }()
	eventually(t, "waiter", func() bool { return s.Limiter().Waiting() == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	eventually(t, "queue drained", func() bool { return s.Limiter().Waiting() == 0 })
	fc.NextMinute()
	time.Sleep(10 * time.Millisecond)
	if f.calls.Load() != 1 {
		t.Fatalf("%d calls: the abandoned call went out", f.calls.Load())
	}
}

func TestRateLimitedCallRetriesInTheNextMinute(t *testing.T) {
	fc := newFakeClock()
	f := &fakeFetcher{script: []error{&domain.Error{Reason: domain.ReasonRateLimited, Status: 429, Credits: domain.NoCredits}}}
	s := newService(t, 8, f, fc)
	done := make(chan error, 1)
	go func() { _, err := s.Get(context.Background(), req("quote", "A", domain.Backtest)); done <- err }()
	eventually(t, "second try waits", func() bool { return s.Limiter().Waiting() == 1 })
	if f.calls.Load() != 1 {
		t.Fatalf("%d calls before the next minute", f.calls.Load())
	}
	fc.NextMinute()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 2 {
		t.Fatalf("%d calls, want 2", f.calls.Load())
	}
}

func TestTransientFailuresRetryThenGiveUp(t *testing.T) {
	unavailable := &domain.Error{Reason: domain.ReasonUnavailable, Status: 503, Credits: domain.NoCredits}
	f := &fakeFetcher{script: []error{unavailable, unavailable}}
	s := newService(t, 50, f, newFakeClock())
	if _, err := s.Get(context.Background(), req("quote", "A", domain.Daily)); err != nil {
		t.Fatal(err)
	}
	if f.calls.Load() != 3 {
		t.Fatalf("%d calls, want 3", f.calls.Load())
	}

	g := &fakeFetcher{script: []error{unavailable, unavailable, unavailable, unavailable, unavailable}}
	s = newService(t, 50, g, newFakeClock())
	_, err := s.Get(context.Background(), req("quote", "B", domain.Daily))
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if g.calls.Load() != int64(service.DefaultConfig().MaxAttempts) {
		t.Fatalf("%d calls", g.calls.Load())
	}
}

func TestNoDataIsCachedForADayButUnauthorizedIsNot(t *testing.T) {
	r := req("earnings", "ZZZ", domain.Daily)
	for _, cached := range []*domain.Error{
		{Reason: domain.ReasonNoData, Status: 404, Credits: domain.NoCredits},
		{Reason: domain.ReasonInvalid, Status: 400, Credits: domain.NoCredits},
	} {
		fc := newFakeClock()
		f := &fakeFetcher{script: []error{cached, cached}}
		s := newService(t, 50, f, fc)
		for range 3 {
			if _, err := s.Get(context.Background(), r); !errors.Is(err, cached) {
				t.Fatalf("err %v", err)
			}
		}
		if f.calls.Load() != 1 {
			t.Fatalf("%v: %d calls, want 1", cached, f.calls.Load())
		}
		fc.Advance(24*time.Hour + time.Second)
		if _, err := s.Get(context.Background(), r); !errors.Is(err, cached) {
			t.Fatalf("err %v", err)
		}
		if f.calls.Load() != 2 {
			t.Fatalf("%v: %d calls after a day, want 2", cached, f.calls.Load())
		}
	}

	unauthorized := &domain.Error{Reason: domain.ReasonUnauthorized, Status: 401, Credits: domain.NoCredits}
	g := &fakeFetcher{script: []error{unauthorized, unauthorized}}
	s := newService(t, 50, g, newFakeClock())
	for range 2 {
		if _, err := s.Get(context.Background(), r); !errors.Is(err, domain.ErrUnauthorized) {
			t.Fatalf("err %v", err)
		}
	}
	if g.calls.Load() != 2 {
		t.Fatalf("%d calls, a 401 must not be cached", g.calls.Load())
	}
}

func TestJoiningWithHigherPriorityRaisesTheWaitingCall(t *testing.T) {
	fc := newFakeClock()
	f := &fakeFetcher{}
	s := newService(t, 1, f, fc)
	if _, err := s.Get(context.Background(), req("quote", "A", domain.Daily)); err != nil {
		t.Fatal(err)
	}
	var newsDone, dailyDone atomic.Bool
	go func() { _, _ = s.Get(context.Background(), req("quote", "N", domain.News)); newsDone.Store(true) }()
	eventually(t, "news waits", func() bool { return s.Limiter().Waiting() == 1 })
	go func() { _, _ = s.Get(context.Background(), req("quote", "D", domain.Daily)); dailyDone.Store(true) }()
	eventually(t, "daily waits", func() bool { return s.Limiter().Waiting() == 2 })
	// A backtest asks for the news call: it now outranks the daily call and takes the next credit.
	go func() { _, _ = s.Get(context.Background(), req("quote", "N", domain.Backtest)) }()
	eventually(t, "joined", func() bool { return s.Limiter().Waiting() == 2 })
	time.Sleep(20 * time.Millisecond)
	fc.NextMinute()
	eventually(t, "news call", newsDone.Load)
	time.Sleep(10 * time.Millisecond)
	if dailyDone.Load() {
		t.Fatal("the daily call went first")
	}
}

func TestCallerAfterTheLastWaiterLeftStartsAFreshCall(t *testing.T) {
	f := &fakeFetcher{gate: make(chan struct{})}
	s := newService(t, 5, f, newFakeClock())
	r := req("quote", "AAPL", domain.Daily)
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := s.Get(ctx, r); first <- err }()
	eventually(t, "first call", func() bool { return f.calls.Load() == 1 })
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("first: %v", err)
	}
	// The first caller is gone and the flight is cancelled; the next caller must not join it.
	second := make(chan error, 1)
	go func() { _, err := s.Get(context.Background(), r); second <- err }()
	eventually(t, "fresh call", func() bool { return f.calls.Load() == 2 })
	close(f.gate)
	if err := <-second; err != nil {
		t.Fatalf("second: %v", err)
	}
}

func TestEndlessRateLimitingGivesUp(t *testing.T) {
	fc := newFakeClock()
	limited := &domain.Error{Reason: domain.ReasonRateLimited, Status: 429, Credits: domain.NoCredits}
	f := &fakeFetcher{script: []error{limited, limited, limited, limited}}
	s := newService(t, 5, f, fc)
	done := make(chan error, 1)
	go func() { _, err := s.Get(context.Background(), req("quote", "A", domain.Backtest)); done <- err }()
	for range 2 {
		eventually(t, "paused", func() bool { return s.Limiter().Waiting() == 1 })
		fc.NextMinute()
	}
	if err := <-done; !errors.Is(err, domain.ErrRateLimited) {
		t.Fatalf("err %v", err)
	}
	if f.calls.Load() != 3 {
		t.Fatalf("%d calls, want 3", f.calls.Load())
	}
}

type fakeMetrics struct {
	mu    sync.Mutex
	spent int
	left  []int
}

func (m *fakeMetrics) CreditsSpent(n int) { m.mu.Lock(); m.spent += n; m.mu.Unlock() }
func (m *fakeMetrics) CreditsLeft(n int)  { m.mu.Lock(); m.left = append(m.left, n); m.mu.Unlock() }

func TestResponseRecordsCreditMetrics(t *testing.T) {
	fc := newFakeClock()
	cfg := service.DefaultConfig()
	clock := fc.clock()
	m := &fakeMetrics{}
	f := &fakeFetcher{credits: domain.Credits{Used: 5, Left: 605}}
	s, err := service.New(cfg, f, service.Options{Clock: &clock, Metrics: m})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background(), req("quote", "AAPL", domain.Priority(0))); err != nil {
		t.Fatal(err)
	}
	if m.spent != 1 || len(m.left) != 1 || m.left[0] != 605 {
		t.Fatalf("spent %d, left %v; want 1 and [605]", m.spent, m.left)
	}
	// An answer without the header counts the credit but leaves the gauge alone.
	f.credits = domain.Credits{}
	if _, err := s.Get(context.Background(), req("quote", "MSFT", domain.Priority(0))); err != nil {
		t.Fatal(err)
	}
	if m.spent != 2 || len(m.left) != 1 {
		t.Fatalf("spent %d, left %v after an answer without header", m.spent, m.left)
	}
}

func TestPreviousMinuteAnswerLeavesGaugeAlone(t *testing.T) {
	fc := newFakeClock()
	clock := fc.clock()
	m := &fakeMetrics{}
	f := &fakeFetcher{credits: domain.Credits{Used: 5, Left: 605}, gate: make(chan struct{})}
	s, err := service.New(service.DefaultConfig(), f, service.Options{Clock: &clock, Metrics: m})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Get(context.Background(), req("quote", "AAPL", domain.Priority(0)))
		done <- err
	}()
	eventually(t, "fetch started", func() bool { return f.calls.Load() == 1 })
	fc.NextMinute() // the answer arrives in a later minute than its ticket
	f.gate <- struct{}{}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.spent != 1 || len(m.left) != 0 {
		t.Fatalf("spent %d, left %v; want 1 and no gauge update", m.spent, m.left)
	}
}
