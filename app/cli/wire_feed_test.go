package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/app/api"
	"td-alerts/app/platform/metrics"
	"td-alerts/app/platform/sqlite"
	"td-alerts/app/server"
	streamservice "td-alerts/app/stream/service"
	feedworker "td-alerts/app/stream/worker"
	"td-alerts/internal/tdstub"
)

// liveStub serves the WebSocket half of the stub over a synthetic source:
// BTC/USD and EUR/USD with a series, and n stocks. It returns the feed URL.
func liveStub(t *testing.T, stocks int) (string, *tdstub.WSServer) {
	t.Helper()
	end := time.Now().UTC().Truncate(time.Minute).Add(-12 * time.Hour)
	series := func(start, step float64) *tdstub.WSSeries {
		s := &tdstub.WSSeries{Decimals: 5}
		for i := 3000; i >= 0; i-- {
			o := start + step*float64(i%7)
			s.Bars = append(s.Bars, tdstub.WSBar{Time: end.Add(-time.Duration(i) * time.Minute), Open: o, High: o + 3*step, Low: o - step, Close: o + 2*step})
		}
		return s
	}
	src := &tdstub.WSSource{
		Series: map[string]*tdstub.WSSeries{"BTC/USD": series(47000, 5), "EUR/USD": series(1.07, 0.0001)},
		Instruments: []tdstub.WSInstrument{
			{Symbol: "BTC/USD", Exchange: "Binance", Type: "DIGITAL_CURRENCY"},
			{Symbol: "EUR/USD", Exchange: "PHYSICAL CURRENCY", Type: "PHYSICAL_CURRENCY"},
		},
	}
	for i := range stocks {
		src.Instruments = append(src.Instruments, tdstub.WSInstrument{Symbol: fmt.Sprintf("S%03d", i), Exchange: "NASDAQ", Type: "COMMON_STOCK"})
	}
	srv, err := tdstub.NewWSServer(tdstub.WSConfig{Source: src, TickMin: 20 * time.Millisecond, TickMax: 40 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { srv.DropAll() })
	return "ws" + strings.TrimPrefix(ts.URL, "http") + tdstub.WSPath, srv
}

// liveWiring wires the stream and the rules (then more, in order) over the
// database at path with the feed pointed at url, and runs the workers (flush and
// feed) until stop or the end of the test; stop shuts them down gracefully and
// closes the database.
func liveWiring(t *testing.T, url, path string, more ...func(*wiring) error) (w *wiring, stop func()) {
	t.Helper()
	db, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	w = &wiring{store: liteStorage(db), metrics: metrics.New(), readiness: &server.Readiness{}, logger: slog.New(slog.DiscardHandler)}
	w.cfg.Stream.Config = streamservice.DefaultConfig()
	w.cfg.Feed.Config = feedworker.Config{URL: url, Heartbeat: 100 * time.Millisecond, Silence: time.Second,
		BackoffMin: 10 * time.Millisecond, BackoffMax: 50 * time.Millisecond,
		ReconcileEvery: 20 * time.Millisecond, LimitRetry: 200 * time.Millisecond, MaxSymbols: 500}
	w.cfg.MarketData.Client.APIKey = "k"
	for _, wire := range append([]func(*wiring) error{wireStream, wireRules}, more...) {
		if err := wire(w); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runAll(ctx, w.logger, w.workers) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("workers stopped with %v", err)
			}
			_ = db.Close()
		})
	}
	t.Cleanup(stop)
	return w, stop
}

func createLiveRule(t *testing.T, w *wiring, name string, symbols []string, cond string) string {
	t.Helper()
	id, err := w.rules.Create(context.Background(), "u1", name, symbols, json.RawMessage(cond))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func count(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func eventually(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func metricsText(t *testing.T, w *wiring) string {
	t.Helper()
	rec := httptest.NewRecorder()
	w.metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	b, _ := io.ReadAll(rec.Body)
	return string(b)
}

// TestLiveFeedPriceRuleFiresIndicatorRuleWarmsAndUnsubscribeForgets runs the
// wired feed against the stub: a price-only live rule fires at once, an
// indicator rule stays unknown while its pair warms up (6b clears it), and
// deleting the rule unsubscribes the symbol and erases its last tick on disk.
func TestLiveFeedPriceRuleFiresIndicatorRuleWarmsAndUnsubscribeForgets(t *testing.T) {
	url, _ := liveStub(t, 0)
	w, _ := liveWiring(t, url, filepath.Join(t.TempDir(), "db"))
	health := server.Health{Readiness: w.readiness}
	eventually(t, "feed ready", 2*time.Second, func() bool {
		resp, _ := health.GetReadyz(context.Background(), api.GetReadyzRequestObject{})
		_, ok := resp.(api.GetReadyz200JSONResponse)
		return ok
	})

	price := createLiveRule(t, w, "btc price", []string{"BTC/USD"}, `{"left":{"price":{}},"op":"gt","right":{"value":1}}`)
	ind := createLiveRule(t, w, "eur sma", []string{"EUR/USD"},
		`{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"sma","interval":"1min","time_period":2}}}`)
	eventually(t, "the price-only alert", 3*time.Second, func() bool {
		return count(t, w.store.read, `SELECT count(*) FROM alerts WHERE rule_id = ? AND symbol = 'BTC/USD'`, price) == 1
	})
	eventually(t, "EUR/USD ticks on disk", 3*time.Second, func() bool {
		return count(t, w.store.read, `SELECT count(*) FROM symbol_state WHERE symbol = 'EUR/USD'`) == 1
	})
	if n := count(t, w.store.read, `SELECT count(*) FROM alerts WHERE rule_id = ?`, ind); n != 0 {
		t.Errorf("the indicator rule fired %d times while its pair warms up", n)
	}
	if !strings.Contains(metricsText(t, w), "tdalerts_ticks_total") {
		t.Error("no tick counted")
	}

	if err := w.rules.Delete(context.Background(), "u1", price); err != nil {
		t.Fatal(err)
	}
	eventually(t, "BTC/USD last tick erased on disk", 3*time.Second, func() bool {
		return count(t, w.store.read, `SELECT count(*) FROM symbol_state WHERE symbol = 'BTC/USD'`) == 0
	})
	time.Sleep(1200 * time.Millisecond) // one flush later, no late tick brought it back
	if n := count(t, w.store.read, `SELECT count(*) FROM symbol_state WHERE symbol = 'BTC/USD'`); n != 0 {
		t.Error("BTC/USD last tick is back after the unsubscribe")
	}
	if wanted := w.engine.Wanted(); len(wanted) != 1 || wanted["EUR/USD"] != 1 {
		t.Errorf("wanted %v, want only EUR/USD", wanted)
	}
}

// TestLiveFeedCryptoStreamsPast600Stocks: with rules on 600 stocks the 500
// slots fill up, BTC/USD still gets one and fires, and the 101 symbols left
// over are pending in the metrics while rules are still accepted.
func TestLiveFeedCryptoStreamsPast600Stocks(t *testing.T) {
	url, _ := liveStub(t, 600)
	w, _ := liveWiring(t, url, filepath.Join(t.TempDir(), "db"))
	stocks := make([]string, 600)
	for i := range stocks {
		stocks[i] = fmt.Sprintf("S%03d", i)
	}
	createLiveRule(t, w, "stocks", stocks, `{"left":{"price":{}},"op":"lt","right":{"value":0}}`)
	eventually(t, "500 stocks pending or subscribed", 3*time.Second, func() bool {
		return strings.Contains(metricsText(t, w), "tdalerts_feed_pending_symbols 100\n")
	})
	btc := createLiveRule(t, w, "btc", []string{"BTC/USD"}, `{"left":{"price":{}},"op":"gt","right":{"value":1}}`)
	eventually(t, "the BTC/USD alert", 5*time.Second, func() bool {
		return count(t, w.store.read, `SELECT count(*) FROM alerts WHERE rule_id = ?`, btc) == 1
	})
	eventually(t, "101 pending", 3*time.Second, func() bool {
		return strings.Contains(metricsText(t, w), "tdalerts_feed_pending_symbols 101\n")
	})
}

// TestLiveFeedKeepsTheLastTickAcrossDropAndRestart: a drop and a graceful
// restart are not unsubscribes, so a wanted symbol keeps its last tick on disk
// (warm-up covers the gap); only a deleted rule's symbol loses it.
func TestLiveFeedKeepsTheLastTickAcrossDropAndRestart(t *testing.T) {
	url, stub := liveStub(t, 0)
	path := filepath.Join(t.TempDir(), "db")
	w, stop := liveWiring(t, url, path)
	createLiveRule(t, w, "btc", []string{"BTC/USD"}, `{"left":{"price":{}},"op":"lt","right":{"value":0}}`)
	stored := func(w *wiring) int {
		return count(t, w.store.read, `SELECT count(*) FROM symbol_state WHERE symbol = 'BTC/USD'`)
	}
	eventually(t, "BTC/USD last tick on disk", 3*time.Second, func() bool { return stored(w) == 1 })

	stub.DropAll()
	eventually(t, "reconnected", 3*time.Second, func() bool {
		return strings.Contains(metricsText(t, w), "tdalerts_feed_reconnects_total 1\n")
	})
	time.Sleep(200 * time.Millisecond)
	if stored(w) != 1 {
		t.Fatal("a drop erased the BTC/USD last tick")
	}
	stop()

	w2, _ := liveWiring(t, url, path)
	if stored(w2) != 1 {
		t.Fatal("a graceful stop erased the BTC/USD last tick")
	}
	eventually(t, "feed ready after restart", 2*time.Second, func() bool {
		resp, _ := server.Health{Readiness: w2.readiness}.GetReadyz(context.Background(), api.GetReadyzRequestObject{})
		_, ok := resp.(api.GetReadyz200JSONResponse)
		return ok
	})
	time.Sleep(200 * time.Millisecond)
	if stored(w2) != 1 {
		t.Fatal("the restarted feed erased the BTC/USD last tick")
	}
}
