package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	clusterdomain "td-alerts/app/cluster/domain"
	cluster "td-alerts/app/cluster/service"
	"td-alerts/app/news/domain"
)

type fakeChecker struct {
	mu      sync.Mutex
	rules   map[string][]domain.Rule
	fail    map[string]int // failures left per symbol
	errs    map[string]error
	calls   map[string][]time.Time
	running int
	most    int
	hold    time.Duration
}

func newFake(rules map[string][]domain.Rule) *fakeChecker {
	return &fakeChecker{rules: rules, fail: map[string]int{}, calls: map[string][]time.Time{}}
}

func (f *fakeChecker) Rules(context.Context) (map[string][]domain.Rule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string][]domain.Rule, len(f.rules))
	for k, v := range f.rules {
		out[k] = v
	}
	return out, nil
}

func (f *fakeChecker) Check(_ context.Context, symbol string, _ []domain.Rule) error {
	f.mu.Lock()
	f.calls[symbol] = append(f.calls[symbol], time.Now())
	f.running++
	f.most = max(f.most, f.running)
	fail := f.fail[symbol] > 0
	if fail {
		f.fail[symbol]--
	}
	hold := f.hold
	err := f.errs[symbol]
	f.mu.Unlock()
	time.Sleep(hold)
	f.mu.Lock()
	f.running--
	f.mu.Unlock()
	if fail {
		return errors.New("boom")
	}
	return err
}

func (f *fakeChecker) count(symbol string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls[symbol])
}

func (f *fakeChecker) set(symbol string, rules ...domain.Rule) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(rules) == 0 {
		delete(f.rules, symbol)
	} else {
		f.rules[symbol] = rules
	}
}

func run(t *testing.T, f *fakeChecker, cfg Config, opts ...Option) *Worker {
	t.Helper()
	return runLogged(t, f, cfg, slog.New(slog.DiscardHandler), opts...)
}

func runLogged(t *testing.T, f *fakeChecker, cfg Config, log *slog.Logger, opts ...Option) *Worker {
	t.Helper()
	w := New(f, cfg, time.Now, log, opts...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return w
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestPollsEverySymbolAtTheInterval(t *testing.T) {
	f := newFake(map[string][]domain.Rule{"AAPL": {{ID: "r1"}}, "MSFT": {{ID: "r2"}}})
	run(t, f, Config{Interval: 60 * time.Millisecond, RetryAfter: time.Hour, Concurrency: 2})
	waitFor(t, "a first poll of both", func() bool { return f.count("AAPL") == 1 && f.count("MSFT") == 1 })
	waitFor(t, "a second poll", func() bool { return f.count("AAPL") >= 2 })
	f.mu.Lock()
	gap := f.calls["AAPL"][1].Sub(f.calls["AAPL"][0])
	f.mu.Unlock()
	if gap < 60*time.Millisecond {
		t.Errorf("second poll after %v, want at least the interval", gap)
	}
}

// A new rule is polled at once; a Wake without a new rule polls nothing; a symbol whose rules went is
// polled no more.
func TestWakeOnRuleChange(t *testing.T) {
	f := newFake(map[string][]domain.Rule{"AAPL": {{ID: "r1"}}})
	w := run(t, f, Config{Interval: time.Hour, RetryAfter: time.Hour, Concurrency: 1})
	waitFor(t, "the first poll", func() bool { return f.count("AAPL") == 1 })
	w.Wake()
	time.Sleep(30 * time.Millisecond)
	if n := f.count("AAPL"); n != 1 {
		t.Errorf("a Wake without a new rule polled %d times, want 1", n)
	}
	f.set("AAPL", domain.Rule{ID: "r1"}, domain.Rule{ID: "r2"})
	f.set("MSFT", domain.Rule{ID: "r3"})
	w.Wake()
	waitFor(t, "the new rules polled", func() bool { return f.count("AAPL") == 2 && f.count("MSFT") == 1 })
}

func TestFailureIsRetriedAfterRetryAfter(t *testing.T) {
	f := newFake(map[string][]domain.Rule{"AAPL": {{ID: "r1"}}})
	f.fail["AAPL"] = 1
	run(t, f, Config{Interval: time.Hour, RetryAfter: 40 * time.Millisecond, Concurrency: 1})
	waitFor(t, "the retry", func() bool { return f.count("AAPL") == 2 })
	f.mu.Lock()
	gap := f.calls["AAPL"][1].Sub(f.calls["AAPL"][0])
	f.mu.Unlock()
	if gap < 40*time.Millisecond {
		t.Errorf("retried after %v, want at least RetryAfter", gap)
	}
}

func TestConcurrencyIsBounded(t *testing.T) {
	rules := map[string][]domain.Rule{}
	for _, s := range []string{"A", "B", "C", "D", "E", "F"} {
		rules[s] = []domain.Rule{{ID: s}}
	}
	f := newFake(rules)
	f.hold = 20 * time.Millisecond
	run(t, f, Config{Interval: time.Hour, RetryAfter: time.Hour, Concurrency: 2})
	waitFor(t, "every symbol polled", func() bool {
		for s := range rules {
			if f.count(s) == 0 {
				return false
			}
		}
		return true
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.most != 2 {
		t.Errorf("at most %d steps ran at once, want 2", f.most)
	}
}

func TestConfig(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Error(err)
	}
	err := Config{}.Validate()
	for _, name := range []string{"NEWS_POLL_INTERVAL", "NEWS_RETRY_AFTER", "NEWS_CONCURRENCY"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("error %v does not name %s", err, name)
		}
	}
}

// ownership is a settable symbol set with a change channel.
type ownership struct {
	mu      sync.Mutex
	owned   map[string]bool
	changes chan cluster.Change
}

func newOwnership(symbols ...string) *ownership {
	o := &ownership{owned: map[string]bool{}, changes: make(chan cluster.Change)}
	for _, s := range symbols {
		o.owned[s] = true
	}
	return o
}

func (o *ownership) Owns(symbol string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.owned[symbol]
}

func (o *ownership) Changes() <-chan cluster.Change { return o.changes }

func (o *ownership) setOwned(symbol string, owned bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if owned {
		o.owned[symbol] = true
	} else {
		delete(o.owned, symbol)
	}
}

// move updates the owned set as the cluster does, then announces the change.
func (o *ownership) move(c cluster.Change) {
	for _, s := range c.Gained {
		o.setOwned(s, true)
	}
	for _, s := range c.Lost {
		o.setOwned(s, false)
	}
	o.changes <- c
}

// Only owned symbols are polled; a gained symbol is polled at once and a lost one no longer.
func TestPollsOnlyOwnedSymbols(t *testing.T) {
	f := newFake(map[string][]domain.Rule{"AAPL": {{ID: "r1"}}, "MSFT": {{ID: "r2"}}})
	own := newOwnership("AAPL")
	run(t, f, Config{Interval: 40 * time.Millisecond, RetryAfter: time.Hour, Concurrency: 1}, WithOwnership(own))
	waitFor(t, "AAPL polled", func() bool { return f.count("AAPL") >= 1 })
	time.Sleep(20 * time.Millisecond)
	if n := f.count("MSFT"); n != 0 {
		t.Fatalf("MSFT (not owned) polled %d times", n)
	}
	own.move(cluster.Change{Gained: []string{"MSFT"}, Lost: []string{"AAPL"}})
	waitFor(t, "the gained MSFT polled", func() bool { return f.count("MSFT") >= 1 })
	aapl := f.count("AAPL")
	time.Sleep(150 * time.Millisecond) // more than three intervals
	if n := f.count("AAPL"); n != aapl {
		t.Errorf("the lost AAPL polled again: %d → %d", aapl, n)
	}
}

// A Gained symbol that is still scheduled is polled at once, not at its next interval.
func TestGainedSymbolIsPolledAtOnce(t *testing.T) {
	f := newFake(map[string][]domain.Rule{"AAPL": {{ID: "r1"}}})
	own := newOwnership("AAPL")
	run(t, f, Config{Interval: time.Hour, RetryAfter: time.Hour, Concurrency: 1}, WithOwnership(own))
	waitFor(t, "AAPL polled", func() bool { return f.count("AAPL") == 1 })
	own.move(cluster.Change{Gained: []string{"AAPL"}})
	waitFor(t, "AAPL polled again on Gained", func() bool { return f.count("AAPL") == 2 })
}

// A fenced step is not a failure: it is logged at info, and the symbol, no longer owned, is dropped.
func TestFencedSymbolIsDropped(t *testing.T) {
	f := newFake(map[string][]domain.Rule{"AAPL": {{ID: "r1"}}})
	f.errs = map[string]error{"AAPL": fmt.Errorf("news check of AAPL: %w", clusterdomain.ErrFenced{Symbols: []string{"AAPL"}})}
	f.hold = 50 * time.Millisecond
	own := newOwnership("AAPL")
	var logs syncBuffer
	runLogged(t, f, Config{Interval: time.Hour, RetryAfter: 20 * time.Millisecond, Concurrency: 1},
		slog.New(slog.NewTextHandler(&logs, nil)), WithOwnership(own))
	waitFor(t, "AAPL step started", func() bool { return f.count("AAPL") == 1 })
	own.setOwned("AAPL", false) // the lease is gone; the cluster notices after the commit was fenced
	time.Sleep(200 * time.Millisecond)
	if n := f.count("AAPL"); n != 1 {
		t.Errorf("fenced AAPL polled %d times, want once", n)
	}
	if out := logs.String(); strings.Contains(out, "level=WARN") || strings.Contains(out, "level=ERROR") || !strings.Contains(out, "fenced") {
		t.Errorf("logs:\n%s", out)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
