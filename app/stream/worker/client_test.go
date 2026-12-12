package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func subscribeCount(f *fakeServer, conn int, symbol string) int {
	n := 0
	for _, r := range f.requests() {
		if r.Conn == conn && r.Action == "subscribe" && slices.Contains(r.Symbols, symbol) {
			n++
		}
	}
	return n
}

func TestTickCarriesTimestampAndReceivedAt(t *testing.T) {
	f := newFake(t, 500, allKnown)
	rec := &recorder{}
	at := time.Date(2026, 12, 12, 10, 0, 7, 0, time.UTC)
	c := start(t, fastConfig(f.url()), "key", rec, Deps{Now: func() time.Time { return at }})
	c.Want(set("BTC/USD"))
	waitFor(t, "subscribed", time.Second, func() bool { return c.Pending() == 0 })
	ts := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	f.push(0, "BTC/USD", 47000.5, ts.Unix())
	f.push(0, "BTC/USD", 47001, ts.Unix()) // equal timestamps are normal
	waitFor(t, "ticks", time.Second, func() bool { return len(rec.all()) == 2 })
	got := rec.all()
	if got[0].Symbol != "BTC/USD" || got[0].Price != 47000.5 || !got[0].TS.Equal(ts) || !got[0].ReceivedAt.Equal(at) {
		t.Fatalf("tick = %+v", got[0])
	}
	if got[1].Price != 47001 || !got[1].TS.Equal(ts) {
		t.Fatalf("second tick = %+v", got[1])
	}
}

func TestReconnectAfterDropResubscribesWholeSet(t *testing.T) {
	f := newFake(t, 500, allKnown)
	m := &fakeMetrics{}
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{Metrics: m})
	c.Want(set("AAPL", "BTC/USD", "EUR/USD"))
	waitFor(t, "first subscription", time.Second, func() bool { return c.Pending() == 0 })
	f.drop(true)
	waitFor(t, "second connection", 2*time.Second, func() bool { return f.connCount() >= 2 })
	waitFor(t, "resubscribed", time.Second, func() bool { return c.Pending() == 0 })
	var second []string
	for _, r := range f.requests() {
		if r.Conn == 1 && r.Action == "subscribe" {
			second = append(second, r.Symbols...)
		}
	}
	slices.Sort(second)
	if !slices.Equal(second, []string{"AAPL", "BTC/USD", "EUR/USD"}) {
		t.Fatalf("second connection subscribed %v", second)
	}
	if n, _ := m.get(); n != 1 {
		t.Fatalf("Reconnected called %d times", n)
	}
}

func TestReconnectAfterSilence(t *testing.T) {
	f := newFake(t, 500, allKnown)
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{})
	c.Want(set("BTC/USD"))
	waitFor(t, "subscribed", time.Second, func() bool { return c.Pending() == 0 })
	f.setMute(true) // no answers, not even to heartbeats
	waitFor(t, "reconnect after silence", 2*time.Second, func() bool { return f.connCount() >= 2 })
	f.setMute(false)
	waitFor(t, "resubscribed", time.Second, func() bool { return c.Pending() == 0 })
}

func TestHeartbeatSentAndKeepsConnection(t *testing.T) {
	f := newFake(t, 500, allKnown)
	start(t, fastConfig(f.url()), "key", &recorder{}, Deps{})
	waitFor(t, "ten heartbeats", 2*time.Second, func() bool {
		n := 0
		for _, r := range f.requests() {
			if r.Action == "heartbeat" {
				n++
			}
		}
		return n >= 10 // more than Silence / Heartbeat: the answers keep the line alive
	})
	if f.connCount() != 1 {
		t.Fatalf("heartbeats must keep one connection, got %d", f.connCount())
	}
}

func TestOneMessagePerReconcileInterval(t *testing.T) {
	f := newFake(t, 500, allKnown)
	cfg := fastConfig(f.url())
	cfg.ReconcileEvery = 60 * time.Millisecond
	c := start(t, cfg, "key", &recorder{}, Deps{})
	c.Want(set("A"))
	waitFor(t, "A", time.Second, func() bool { return c.Pending() == 0 })
	c.Want(set("B")) // unsubscribe A, then subscribe B: two messages
	waitFor(t, "B", 2*time.Second, func() bool { return slices.Equal(c.Subscribed(), []string{"B"}) })
	var events []request
	for _, r := range f.requests() {
		if r.Action != "heartbeat" {
			events = append(events, r)
		}
	}
	if len(events) != 3 {
		t.Fatalf("events = %+v", events)
	}
	for i := 1; i < len(events); i++ {
		if gap := events[i].At.Sub(events[i-1].At); gap < 45*time.Millisecond {
			t.Fatalf("messages %d and %d only %s apart", i-1, i, gap)
		}
	}
	if events[1].Action != "unsubscribe" || events[2].Action != "subscribe" {
		t.Fatalf("order = %+v", events)
	}
}

func TestDefaultPacingStaysUnderEventLimit(t *testing.T) {
	// One message per second is 60 a minute, under the 100 a minute limit.
	if c := DefaultConfig(); 60*time.Second/c.ReconcileEvery > 100 {
		t.Fatalf("reconcile every %s allows more than 100 events a minute", c.ReconcileEvery)
	}
}

func TestLimitRejectedSymbolsStayWantedAndAreRetried(t *testing.T) {
	f := newFake(t, 2, allKnown)
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{})
	c.Want(set("A", "B", "C"))
	waitFor(t, "two subscribed", time.Second, func() bool { return len(c.Subscribed()) == 2 })
	if c.Pending() != 1 {
		t.Fatalf("pending = %d", c.Pending())
	}
	// The limit frees up (the old connection of a restart is released): C comes in by retry.
	f.release("A")
	waitFor(t, "C retried", time.Second, func() bool { return c.Pending() == 0 })
	if n := subscribeCount(f, 0, "C"); n < 2 {
		t.Fatalf("C was requested %d times", n)
	}
}

func TestLimitRetryIsPaced(t *testing.T) {
	f := newFake(t, 0, allKnown)
	cfg := fastConfig(f.url())
	cfg.LimitRetry = 100 * time.Millisecond
	c := start(t, cfg, "key", &recorder{}, Deps{})
	c.Want(set("A"))
	time.Sleep(450 * time.Millisecond)
	if n := subscribeCount(f, 0, "A"); n < 3 || n > 6 {
		t.Fatalf("%d subscribe attempts in 450ms with a 100ms retry", n)
	}
	if c.Pending() != 1 {
		t.Fatalf("pending = %d", c.Pending())
	}
}

func TestUnknownSymbolIsNotRetriedUntilReconnect(t *testing.T) {
	f := newFake(t, 500, func(s string) bool { return s != "NOPE" })
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{})
	c.Want(set("AAPL", "NOPE"))
	waitFor(t, "AAPL", time.Second, func() bool { return slices.Equal(c.Subscribed(), []string{"AAPL"}) })
	time.Sleep(300 * time.Millisecond)
	if n := subscribeCount(f, 0, "NOPE"); n != 1 {
		t.Fatalf("NOPE requested %d times on the first connection", n)
	}
	if got := c.Unknown(); !slices.Equal(got, []string{"NOPE"}) || c.Pending() != 0 {
		t.Fatalf("unknown = %v pending = %d", got, c.Pending())
	}
	f.drop(true)
	waitFor(t, "tried again on the new connection", 2*time.Second, func() bool { return subscribeCount(f, 1, "NOPE") == 1 })
}

func TestUnwantedSymbolsAreUnsubscribed(t *testing.T) {
	f := newFake(t, 500, allKnown)
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{})
	c.Want(set("A", "B"))
	waitFor(t, "both", time.Second, func() bool { return len(c.Subscribed()) == 2 })
	c.Want(set("B"))
	waitFor(t, "A gone", time.Second, func() bool { return slices.Equal(c.Subscribed(), []string{"B"}) })
	if f.usedCount() != 1 {
		t.Fatalf("server still charges %d symbols", f.usedCount())
	}
}

// priorityScenario subscribes 600 stocks against a limit of 500, then wants BTC/USD too.
func priorityScenario(t *testing.T, cfg Config) *Client {
	t.Helper()
	c := start(t, cfg, "key", &recorder{}, Deps{})
	want := map[string]int{}
	for i, s := range stocks(600) {
		want[s] = 1 + i%3
	}
	c.Want(want)
	waitFor(t, "500 stocks subscribed", 5*time.Second, func() bool { return len(c.Subscribed()) == 500 })
	if c.Pending() != 100 {
		t.Fatalf("pending = %d, want 100", c.Pending())
	}
	want["BTC/USD"] = 1
	c.Want(want)
	waitFor(t, "BTC/USD subscribed", 5*time.Second, func() bool { return slices.Contains(c.Subscribed(), "BTC/USD") })
	if n := len(c.Subscribed()); n != 500 {
		t.Fatalf("%d subscribed", n)
	}
	// The one evicted is the last in order: the lowest rule count, then the highest name.
	if slices.Contains(c.Subscribed(), "S597") {
		t.Fatal("S597 (rule count 1, last by name among the lowest) should have made room")
	}
	if c.Pending() != 101 {
		t.Fatalf("pending = %d, want 101", c.Pending())
	}
	return c
}

func TestPriorityEvictsLowestForCrypto(t *testing.T) {
	f := newFake(t, 500, allKnown)
	priorityScenario(t, fastConfig(f.url()))
}

func TestPriorityFromTheStartPutsSlashSymbolsFirst(t *testing.T) {
	f := newFake(t, 500, allKnown)
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{})
	want := map[string]int{"BTC/USD": 1}
	for _, s := range stocks(600) {
		want[s] = 5
	}
	c.Want(want)
	waitFor(t, "full", 5*time.Second, func() bool { return len(c.Subscribed()) == 500 })
	if !slices.Contains(c.Subscribed(), "BTC/USD") {
		t.Fatal("BTC/USD must be among the 500")
	}
}

func TestRankOrder(t *testing.T) {
	c := New(DefaultConfig(), "k", noTick, Deps{})
	c.Want(map[string]int{"AAPL": 9, "ZZZ": 1, "EUR/USD": 1, "BTC/USD": 3, "MSFT": 9})
	if got, want := c.ranked, []string{"BTC/USD", "EUR/USD", "AAPL", "MSFT", "ZZZ"}; !slices.Equal(got, want) {
		t.Fatalf("ranked = %v, want %v", got, want)
	}
}

func TestPendingMetricReported(t *testing.T) {
	f := newFake(t, 1, allKnown)
	m := &fakeMetrics{}
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{Metrics: m})
	c.Want(set("A", "B"))
	waitFor(t, "one pending", time.Second, func() bool { _, p := m.get(); return p == 1 })
}

func TestBadKeyFailsAndIsRedacted(t *testing.T) {
	f := newFake(t, 500, allKnown)
	c := New(fastConfig(f.url()), "wrong secret&", noTick, Deps{})
	_, err := c.session(t.Context(), false)
	if err == nil {
		t.Fatal("a bad key must fail the dial")
	}
	if strings.Contains(c.redact(err).Error(), "wrong secret") || strings.Contains(c.redact(err).Error(), "wrong+secret") {
		t.Fatal("key leaked into the error")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.badKeys != 1 {
		t.Fatalf("server saw %d bad keys", f.badKeys)
	}
}

func TestBackoffBetweenFailedDials(t *testing.T) {
	var dials atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		dials.Add(1)
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(ts.Close)
	cfg := fastConfig("ws" + strings.TrimPrefix(ts.URL, "http"))
	cfg.BackoffMin, cfg.BackoffMax = 40*time.Millisecond, 160*time.Millisecond
	start(t, cfg, "key", &recorder{}, Deps{})
	time.Sleep(500 * time.Millisecond)
	// Dials at about 0, 40, 120, 280, 440 ms: backoff doubles up to the cap.
	if n := dials.Load(); n < 3 || n > 6 {
		t.Fatalf("%d dials in 500ms", n)
	}
}

func TestConfigValidate(t *testing.T) {
	if err := DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := DefaultConfig()
	bad.URL = "http://x"
	bad.Heartbeat = 0
	bad.BackoffMax = 0
	bad.MaxSymbols = 0
	err := bad.Validate()
	if err == nil {
		t.Fatal("want errors")
	}
	for _, part := range []string{"TWELVEDATA_WS_URL", "TWELVEDATA_WS_HEARTBEAT", "TWELVEDATA_WS_BACKOFF_MAX", "TWELVEDATA_WS_MAX_SYMBOLS"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error lacks %s: %v", part, err)
		}
	}
}

func TestOnUnsubscribedOnConfirmedUnsubscribe(t *testing.T) {
	f := newFake(t, 500, allKnown)
	u := &unsubLog{}
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{OnUnsubscribed: u.add})
	c.Want(set("A", "B"))
	waitFor(t, "both", time.Second, func() bool { return len(c.Subscribed()) == 2 })
	c.Want(set("B"))
	waitFor(t, "A reported", time.Second, func() bool { return len(u.get()) == 1 })
	if got := u.get(); !slices.Equal(got[0], []string{"A"}) {
		t.Fatalf("reported %v", got)
	}
}

// TestOnUnsubscribedOnConnectionLoss: a drop does not report wanted symbols,
// only one whose unsubscribe was sent and never confirmed.
func TestOnUnsubscribedOnConnectionLoss(t *testing.T) {
	f := newFake(t, 500, allKnown)
	u := &unsubLog{}
	c := start(t, fastConfig(f.url()), "key", &recorder{}, Deps{OnUnsubscribed: u.add})
	c.Want(set("A", "B"))
	waitFor(t, "both", time.Second, func() bool { return len(c.Subscribed()) == 2 })
	f.drop(true)
	waitFor(t, "resubscribed", 2*time.Second, func() bool { return f.connCount() == 2 && len(c.Subscribed()) == 2 })
	if got := u.get(); len(got) != 0 {
		t.Fatalf("a drop reported wanted symbols %v", got)
	}

	f.setMute(true) // the unsubscribe of A gets no answer
	c.Want(set("B"))
	waitFor(t, "unsubscribe sent", time.Second, func() bool {
		return slices.ContainsFunc(f.requests(), func(r request) bool { return r.Conn == 1 && r.Action == "unsubscribe" })
	})
	f.drop(true)
	f.setMute(false)
	waitFor(t, "A reported", 2*time.Second, func() bool { return len(u.get()) == 1 })
	if got := u.get(); !slices.Equal(got[0], []string{"A"}) {
		t.Fatalf("reported %v, want only A", got)
	}
}

func TestBlockedOnTickDoesNotHangShutdown(t *testing.T) {
	f := newFake(t, 500, allKnown)
	entered := make(chan struct{}, 1)
	c := New(fastConfig(f.url()), "key", func(ctx context.Context, _ tickT) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-ctx.Done()
	}, Deps{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	c.Want(set("A"))
	waitFor(t, "subscribed", time.Second, func() bool { return c.Pending() == 0 })
	f.push(0, "A", 1, 1)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("OnTick not called")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestTicksOfUnwantedSymbolsAreDropped(t *testing.T) {
	f := newFake(t, 500, allKnown)
	rec := &recorder{}
	c := start(t, fastConfig(f.url()), "key", rec, Deps{})
	c.Want(set("A"))
	waitFor(t, "subscribed", time.Second, func() bool { return c.Pending() == 0 })
	f.push(0, "B", 1, 1)
	f.push(0, "A", 2, 1)
	waitFor(t, "A tick", time.Second, func() bool { return len(rec.all()) >= 1 })
	if got := rec.all(); len(got) != 1 || got[0].Symbol != "A" {
		t.Fatalf("ticks = %+v", got)
	}
}
