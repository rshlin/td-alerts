package worker

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/app/news/domain"
)

type fakeChecker struct {
	mu      sync.Mutex
	rules   map[string][]domain.Rule
	fail    map[string]int // failures left per symbol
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
	f.mu.Unlock()
	time.Sleep(hold)
	f.mu.Lock()
	f.running--
	f.mu.Unlock()
	if fail {
		return errors.New("boom")
	}
	return nil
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

func run(t *testing.T, f *fakeChecker, cfg Config) *Worker {
	t.Helper()
	w := New(f, cfg, time.Now, slog.New(slog.DiscardHandler))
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
