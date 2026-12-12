package service_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"td-alerts/app/indicator"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// fakeHistory answers warm-up requests with answer and records them.
type fakeHistory struct {
	mu     sync.Mutex
	calls  []string
	answer func(ctx context.Context, call int, symbol, interval string, size int) ([]indicator.Bar, time.Time, error)
}

func (h *fakeHistory) Bars(ctx context.Context, symbol, interval string, size int) ([]indicator.Bar, time.Time, error) {
	h.mu.Lock()
	h.calls = append(h.calls, symbol+" "+interval)
	n := len(h.calls)
	h.mu.Unlock()
	return h.answer(ctx, n, symbol, interval, size)
}

func (h *fakeHistory) got() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.calls)
}

func runWarmUp(t *testing.T, s *service.Stream, h service.History, cfg service.Config, now func() time.Time) {
	t.Helper()
	w := service.NewWarmUp(cfg, s, h, service.WarmUpDeps{Now: now})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run() = %v", err)
		}
	})
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func onTick(t *testing.T, s *service.Stream, tk domain.Tick) {
	t.Helper()
	if err := s.OnTick(context.Background(), tk); err != nil {
		t.Fatal(err)
	}
}

// TestWarmUpWorkerAsksReadyPairsFirstRequestsBeforeRetries: one request at a
// time; BTC/USD is not settled at first, EUR/USD's first request goes before
// BTC/USD's retry, and both end warm.
func TestWarmUpWorkerAsksReadyPairsFirstRequestsBeforeRetries(t *testing.T) {
	s, e, _, _ := newStream(t)
	for _, sym := range []string{"BTC/USD", "EUR/USD", "GBP/USD"} {
		create(t, e, streamRule("r-"+sym, cmp(sma("1min", 2), "gt", val(0)), sym))
	}
	h := &fakeHistory{answer: func(_ context.Context, call int, symbol, _ string, _ int) ([]indicator.Bar, time.Time, error) {
		if symbol == "BTC/USD" && call == 1 {
			return apiBars(time.Minute, -1, 1, 2), at(3, 5), nil // 15:02 not published yet
		}
		return apiBars(time.Minute, -1, 1, 2, 3, 4), at(3, 5), nil
	}}
	cfg := service.DefaultConfig()
	cfg.WarmupConcurrency = 1
	cfg.WarmupRetry = 20 * time.Millisecond
	onTick(t, s, feedTick("BTC/USD", 3, 1, 10))
	onTick(t, s, feedTick("EUR/USD", 3, 1, 10))
	runWarmUp(t, s, h, cfg, nil)
	waitUntil(t, "all warm but GBP/USD (no tick)", func() bool {
		ps := e.Warming()
		return len(ps) == 1 && ps[0].Symbol == "GBP/USD"
	})
	if got := h.got(); !slices.Equal(got, []string{"BTC/USD 1min", "EUR/USD 1min", "BTC/USD 1min"}) {
		t.Fatalf("requests %v", got)
	}
	// A pair is asked only once a tick came since its gap.
	onTick(t, s, feedTick("GBP/USD", 3, 2, 10))
	waitUntil(t, "GBP/USD warm", func() bool { return len(e.Warming()) == 0 })
	if got := h.got(); len(got) != 4 || got[3] != "GBP/USD 1min" {
		t.Fatalf("requests %v", got)
	}
}

// TestWarmUpWorkerBoundsRequestsAndCancelsUnneededOnes.
func TestWarmUpWorkerBoundsRequestsAndCancelsUnneededOnes(t *testing.T) {
	s, e, store, _ := newStream(t)
	syms := []string{"A/B", "C/D", "E/F"}
	for _, sym := range syms {
		create(t, e, streamRule("r-"+sym, cmp(sma("1min", 2), "gt", val(0)), sym))
	}
	var mu sync.Mutex
	inFlight, most := 0, 0
	cancelled := make(chan string, 3)
	release := make(chan struct{})
	h := &fakeHistory{answer: func(ctx context.Context, _ int, symbol, _ string, _ int) ([]indicator.Bar, time.Time, error) {
		mu.Lock()
		inFlight++
		most = max(most, inFlight)
		mu.Unlock()
		defer func() { mu.Lock(); inFlight--; mu.Unlock() }()
		select {
		case <-ctx.Done():
			cancelled <- symbol
			return nil, time.Time{}, ctx.Err()
		case <-release:
			return apiBars(time.Minute, -1, 1, 2, 3, 4), at(3, 5), nil
		}
	}}
	cfg := service.DefaultConfig()
	cfg.WarmupConcurrency = 2
	runWarmUp(t, s, h, cfg, nil)
	for _, sym := range syms {
		onTick(t, s, feedTick(sym, 3, 1, 10))
	}
	waitUntil(t, "two requests", func() bool { return len(h.got()) == 2 })
	remove(t, e, "r-A/B") // nobody needs A/B any more: its request is cancelled
	if got := <-cancelled; got != "A/B" {
		t.Fatalf("cancelled %s", got)
	}
	waitUntil(t, "E/F asked", func() bool { return len(h.got()) == 3 })
	close(release)
	waitUntil(t, "warm", func() bool { return len(e.Warming()) == 0 })
	if most > 2 {
		t.Fatalf("%d requests in flight, want at most 2", most)
	}
	for _, st := range store.committed() {
		for _, k := range st.Rewrite {
			if k.Symbol == "A/B" {
				t.Fatal("merged a pair nobody needs")
			}
		}
	}
}
