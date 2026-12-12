package worker_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	clusterdomain "td-alerts/app/cluster/domain"
	cluster "td-alerts/app/cluster/service"
	"td-alerts/app/daily/service"
	"td-alerts/app/daily/worker"
)

// fakeChecker serves rules by symbol and records checks; a check returns next from the map (zero
// when missing) after hold, or fails for symbols in fail.
type fakeChecker struct {
	mu       sync.Mutex
	rules    map[string][]service.LiveRule
	next     map[string]time.Time
	fail     map[string]bool
	errs     map[string]error // returned by a check of the symbol
	hold     chan struct{}    // when set, a check waits for a receive
	checks   []string
	inFlight int
	maxIn    int
}

func (f *fakeChecker) Rules(context.Context) (map[string][]service.LiveRule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]service.LiveRule{}
	for k, v := range f.rules {
		out[k] = slices.Clone(v)
	}
	return out, nil
}

func (f *fakeChecker) Check(ctx context.Context, symbol string, _ []service.LiveRule) (time.Time, error) {
	f.mu.Lock()
	f.checks = append(f.checks, symbol)
	f.inFlight++
	f.maxIn = max(f.maxIn, f.inFlight)
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inFlight--
	if f.fail[symbol] {
		return time.Time{}, errors.New("503")
	}
	if err := f.errs[symbol]; err != nil {
		return time.Time{}, err
	}
	return f.next[symbol], nil
}

func (f *fakeChecker) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeChecker) count(symbol string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, s := range f.checks {
		if s == symbol {
			n++
		}
	}
	return n
}

func rules(ids ...string) []service.LiveRule {
	out := make([]service.LiveRule, len(ids))
	for i, id := range ids {
		out[i] = service.LiveRule{ID: id, UserID: "u1"}
	}
	return out
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func start(t *testing.T, f *fakeChecker, cfg worker.Config, opts ...worker.Option) *worker.Worker {
	t.Helper()
	return startLogged(t, f, cfg, slog.New(slog.DiscardHandler), opts...)
}

func startLogged(t *testing.T, f *fakeChecker, cfg worker.Config, log *slog.Logger, opts ...worker.Option) *worker.Worker {
	t.Helper()
	w := worker.New(f, cfg, time.Now, log, opts...)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run: %v", err)
		}
	})
	return w
}

// Every symbol is checked at start; then each is checked again when its data expires, and a new rule
// is checked at once (not at its symbol's next expiry); a symbol without rules is no longer checked.
func TestWorkerChecksAtStartOnExpiryAndOnNewRule(t *testing.T) {
	far := time.Now().Add(time.Hour)
	f := &fakeChecker{
		rules: map[string][]service.LiveRule{"AAPL": rules("r1"), "MSFT": rules("r2")},
		next:  map[string]time.Time{"AAPL": far, "MSFT": time.Now().Add(50 * time.Millisecond)},
	}
	w := start(t, f, worker.DefaultConfig())
	eventually(t, "MSFT checked again at its expiry", func() bool { return f.count("MSFT") >= 2 })
	if n := f.count("AAPL"); n != 1 {
		t.Errorf("AAPL checked %d times, want once before its expiry", n)
	}

	// A wake without a new rule changes nothing.
	f.set(func() { f.next["MSFT"] = far })
	w.Wake()
	time.Sleep(50 * time.Millisecond)
	if n := f.count("AAPL"); n != 1 {
		t.Errorf("AAPL checked %d times after a wake without a new rule", n)
	}

	// A new rule on AAPL and one on a new symbol are checked at once.
	f.set(func() {
		f.rules["AAPL"] = rules("r1", "r3")
		f.rules["SPY"] = rules("r4")
		delete(f.rules, "MSFT")
	})
	msft := f.count("MSFT")
	w.Wake()
	eventually(t, "AAPL and SPY checked", func() bool { return f.count("AAPL") == 2 && f.count("SPY") == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := f.count("MSFT"); n != msft {
		t.Errorf("MSFT checked after its rule went: %d → %d", msft, n)
	}
}

// A failed check is retried after RetryAfter, not at once and not at the (unknown) expiry.
func TestWorkerRetriesAFailedCheck(t *testing.T) {
	f := &fakeChecker{
		rules: map[string][]service.LiveRule{"AAPL": rules("r1")},
		next:  map[string]time.Time{"AAPL": time.Now().Add(time.Hour)},
		fail:  map[string]bool{"AAPL": true},
	}
	start(t, f, worker.Config{Concurrency: 1, RetryAfter: 100 * time.Millisecond})
	eventually(t, "the first check", func() bool { return f.count("AAPL") == 1 })
	time.Sleep(30 * time.Millisecond)
	if n := f.count("AAPL"); n != 1 {
		t.Fatalf("retried too soon: %d checks", n)
	}
	f.set(func() { f.fail["AAPL"] = false })
	eventually(t, "the retry", func() bool { return f.count("AAPL") == 2 })
	time.Sleep(200 * time.Millisecond)
	if n := f.count("AAPL"); n != 2 {
		t.Errorf("%d checks after a success with a far expiry, want 2", n)
	}
}

// No more than Concurrency checks run at once, and a new rule's symbol jumps the queue.
func TestWorkerBoundsConcurrencyAndPutsNewRulesFirst(t *testing.T) {
	f := &fakeChecker{rules: map[string][]service.LiveRule{}, next: map[string]time.Time{}, hold: make(chan struct{})}
	far := time.Now().Add(time.Hour)
	for _, s := range []string{"A", "B", "C", "D", "E", "F", "G", "H"} {
		f.rules[s] = rules("r" + s)
		f.next[s] = far
	}
	w := start(t, f, worker.Config{Concurrency: 2, RetryAfter: time.Minute})
	eventually(t, "two checks in flight", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.inFlight == 2 })

	f.set(func() { f.rules["NEW"] = rules("rNEW"); f.next["NEW"] = far })
	w.Wake()
	time.Sleep(20 * time.Millisecond) // let the worker reload while both slots are busy
	f.hold <- struct{}{}
	eventually(t, "NEW checked", func() bool { return f.count("NEW") == 1 })
	f.mu.Lock()
	pos := slices.Index(f.checks, "NEW")
	f.mu.Unlock()
	if pos != 2 {
		t.Errorf("NEW was check #%d, want #2 (right after the two in flight)", pos)
	}
	hold := f.hold
	f.set(func() { f.hold = nil })
	for range 2 {
		hold <- struct{}{} // free the two checks still waiting; later checks no longer wait
	}
	eventually(t, "every symbol checked", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.checks) == 9
	})
	if f.maxIn > 2 {
		t.Errorf("%d checks at once, want at most 2", f.maxIn)
	}
}

func TestConfigValidate(t *testing.T) {
	if err := worker.DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (worker.Config{}).Validate(); err == nil {
		t.Fatal("zero config is valid")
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

// move updates the owned set as the cluster does, then announces the change.
func (o *ownership) move(c cluster.Change) {
	o.mu.Lock()
	for _, s := range c.Gained {
		o.owned[s] = true
	}
	for _, s := range c.Lost {
		delete(o.owned, s)
	}
	o.mu.Unlock()
	o.changes <- c
}

// Only owned symbols are checked; a gained symbol is checked at once and a lost one no longer.
func TestWorkerChecksOnlyOwnedSymbols(t *testing.T) {
	f := &fakeChecker{
		rules: map[string][]service.LiveRule{"AAPL": rules("r1"), "MSFT": rules("r2")},
		next:  map[string]time.Time{"AAPL": time.Now().Add(50 * time.Millisecond), "MSFT": time.Now().Add(time.Hour)},
	}
	own := newOwnership("AAPL")
	start(t, f, worker.Config{Concurrency: 1, RetryAfter: 50 * time.Millisecond}, worker.WithOwnership(own))
	eventually(t, "AAPL checked", func() bool { return f.count("AAPL") >= 1 })
	time.Sleep(20 * time.Millisecond)
	if n := f.count("MSFT"); n != 0 {
		t.Fatalf("MSFT (not owned) checked %d times", n)
	}

	own.move(cluster.Change{Gained: []string{"MSFT"}, Lost: []string{"AAPL"}})
	eventually(t, "the gained MSFT checked", func() bool { return f.count("MSFT") == 1 })
	aapl := f.count("AAPL")
	time.Sleep(150 * time.Millisecond) // three AAPL expiries
	if n := f.count("AAPL"); n != aapl {
		t.Errorf("the lost AAPL checked again: %d → %d", aapl, n)
	}
}

// A Gained symbol that is still scheduled (lost and regained between two reloads) is checked at once,
// not at its next expiry.
func TestWorkerChecksAGainedSymbolAtOnce(t *testing.T) {
	f := &fakeChecker{
		rules: map[string][]service.LiveRule{"AAPL": rules("r1")},
		next:  map[string]time.Time{"AAPL": time.Now().Add(time.Hour)},
	}
	own := newOwnership("AAPL")
	start(t, f, worker.DefaultConfig(), worker.WithOwnership(own))
	eventually(t, "AAPL checked", func() bool { return f.count("AAPL") == 1 })
	own.move(cluster.Change{Gained: []string{"AAPL"}})
	eventually(t, "AAPL checked again on Gained", func() bool { return f.count("AAPL") == 2 })
}

// A fenced check is not a failure: it is logged at info, and the symbol, no longer owned, is dropped.
func TestWorkerDropsAFencedSymbol(t *testing.T) {
	f := &fakeChecker{
		rules: map[string][]service.LiveRule{"AAPL": rules("r1")},
		next:  map[string]time.Time{},
		errs:  map[string]error{"AAPL": fmt.Errorf("daily check of AAPL: %w", clusterdomain.ErrFenced{Symbols: []string{"AAPL"}})},
		hold:  make(chan struct{}),
	}
	own := newOwnership("AAPL")
	var logs syncBuffer
	startLogged(t, f, worker.Config{Concurrency: 1, RetryAfter: 30 * time.Millisecond}, slog.New(slog.NewTextHandler(&logs, nil)), worker.WithOwnership(own))
	eventually(t, "AAPL check started", func() bool { return f.count("AAPL") == 1 })
	// The lease is gone; the cluster notices after the commit was fenced.
	own.mu.Lock()
	delete(own.owned, "AAPL")
	own.mu.Unlock()
	f.hold <- struct{}{}
	time.Sleep(150 * time.Millisecond) // five retry periods
	if n := f.count("AAPL"); n != 1 {
		t.Errorf("fenced AAPL checked %d times, want once", n)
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
