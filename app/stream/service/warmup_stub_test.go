package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/indicator"
	"td-alerts/app/marketdata/client"
	mdservice "td-alerts/app/marketdata/service"
	"td-alerts/app/platform/secret"
	"td-alerts/app/platform/sqlite"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
	"td-alerts/app/stream/worker"
	"td-alerts/internal/tdstub"
)

// marketHistory is the warm-up's History over the market data service, as app/cli wires it.
type marketHistory struct{ md *mdservice.Service }

func (h marketHistory) Bars(ctx context.Context, symbol, interval string, size int) ([]indicator.Bar, time.Time, error) {
	r, err := h.md.Intraday(ctx, symbol, interval, size)
	return r.Bars, r.Sent, err
}

func samplesDir(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("TDALERTS_SAMPLES")
	if dir == "" {
		dir = "../../../testdata/twelvedata"
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("samples directory %s is absent: %v", dir, err)
	}
	return dir
}

// stubClock runs at the speed of the wall clock from a time on the recording's
// axis (shift 0); jump moves it forward, as an idle stop would.
type stubClock struct {
	base, started time.Time
	jumped        atomic.Int64
}

func (c *stubClock) now() time.Time {
	return c.base.Add(time.Since(c.started) + time.Duration(c.jumped.Load()))
}

func (c *stubClock) jumpTo(t time.Time) { c.jumped.Add(int64(t.Sub(c.now()))) }

// creditLog counts the stub's REST calls per minute of the stub's clock and its 429 answers.
type creditLog struct {
	mu       sync.Mutex
	perMin   map[time.Time]int
	rejected int
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

func (l *creditLog) wrap(clock func() time.Time, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/time_series" {
			next.ServeHTTP(w, r)
			return
		}
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		l.mu.Lock()
		defer l.mu.Unlock()
		l.perMin[clock().Truncate(time.Minute)]++
		if rec.status == http.StatusTooManyRequests {
			l.rejected++
		}
	})
}

// warmStub is the stub (REST and WebSocket on one clock) with the market data
// service the warm-up uses.
type warmStub struct {
	clock   *stubClock
	url     string
	md      *mdservice.Service
	credits *creditLog
}

func newWarmStub(t *testing.T, budget int, from time.Time) *warmStub {
	t.Helper()
	dir := samplesDir(t)
	sm, err := tdstub.LoadSamples(dir)
	if err != nil {
		t.Fatal(err)
	}
	src, err := tdstub.LoadWSSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	clock := &stubClock{base: from, started: time.Now()}
	rest, err := tdstub.New(tdstub.Config{Samples: sm, Now: clock.now, CreditLimit: budget})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := tdstub.NewWSServer(tdstub.WSConfig{Source: src, Now: clock.now, TickMin: 40 * time.Millisecond,
		TickMax: 80 * time.Millisecond, ReleaseDelay: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	credits := &creditLog{perMin: map[time.Time]int{}}
	srv := httptest.NewServer(credits.wrap(clock.now, tdstub.Mount(rest, ws)))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { ws.DropAll() })
	c, err := client.New(client.Config{BaseURL: srv.URL, APIKey: "test", Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := mdservice.DefaultConfig()
	cfg.CreditsPerMinute = budget
	mdClock := mdservice.RealClock()
	mdClock.Now = clock.now
	md, err := mdservice.New(cfg, c, mdservice.Options{Clock: &mdClock})
	if err != nil {
		t.Fatal(err)
	}
	return &warmStub{clock: clock, url: srv.URL, md: md, credits: credits}
}

// start runs the live feed and the warm-up of d against the stub until the returned stop.
func (s *warmStub) start(t *testing.T, d *durable) (stop func()) {
	t.Helper()
	fcfg := worker.DefaultConfig()
	fcfg.URL = "ws" + strings.TrimPrefix(s.url, "http") + tdstub.WSPath
	fcfg.ReconcileEvery = 20 * time.Millisecond
	feed := worker.NewFeed(fcfg, secret.Secret("test"), d.stream, d.engine.Wanted, worker.FeedDeps{Now: s.clock.now})
	cfg := service.DefaultConfig()
	cfg.WarmupRetry = 300 * time.Millisecond
	warm := service.NewWarmUp(cfg, d.stream, marketHistory{s.md}, service.WarmUpDeps{Now: s.clock.now})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, run := range []func(context.Context) error{feed.Run, warm.Run} {
		wg.Go(func() {
			if err := run(ctx); err != nil {
				t.Errorf("worker: %v", err)
			}
		})
	}
	return func() { cancel(); wg.Wait() }
}

// apiIndicators are the indicators recorded for BTC/USD and EUR/USD on 1min,
// 5min and 1h, with their parameters and outputs.
var apiIndicators = []struct {
	file, spec string
	outputs    []string
	// nearZero: the values cross zero, where a relative error means nothing.
	nearZero bool
}{
	{"rsi", `"name":"rsi","time_period":14`, []string{"rsi"}, false},
	{"ema", `"name":"ema","time_period":20`, []string{"ema"}, false},
	{"sma", `"name":"sma","time_period":20`, []string{"sma"}, false},
	{"bbands", `"name":"bbands","time_period":20,"sd":2`, []string{"upper_band", "middle_band", "lower_band"}, false},
	{"macd", `"name":"macd","fast_period":12,"slow_period":26,"signal_period":9`, []string{"macd", "macd_signal", "macd_hist"}, true},
	{"roc", `"name":"roc","time_period":9`, []string{"roc"}, true},
}

// recorded returns the API's value of output at bar start from a sample file.
func recorded(t *testing.T, dir, symbol, interval, file, output string, start time.Time) float64 {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "intraday", strings.ReplaceAll(symbol, "/", "-"), interval, file+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Values []map[string]string `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	want := start.Format(time.DateTime)
	for _, row := range doc.Values {
		if row["datetime"] == want {
			v, err := strconv.ParseFloat(row[output], 64)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	t.Fatalf("%s %s %s: no row at %s", symbol, interval, file, want)
	return 0
}

// TestWarmUpAgainstTheStub: live BTC/USD and EUR/USD rules on every recorded
// indicator and interval warm up from /time_series on the stub and fire on their
// first complete step with values within 0.5% of the recorded API values (MACD and
// ROC, which cross zero, within a tiny absolute tolerance), without spending
// more than the configured budget; after two idle minutes and a restart nothing
// fires again.
func TestWarmUpAgainstTheStub(t *testing.T) {
	// Six pairs: the first minute's budget runs out, so retries wait for the next.
	const budget = 6
	// 09:30:58 on the recording: 09:29 is published (at most 56 s after its
	// close); 09:30's minutes are not, so the 5min pair waits for 09:31:00.
	s := newWarmStub(t, budget, time.Date(2026, 12, 12, 9, 30, 58, 0, time.UTC))
	dir := samplesDir(t)
	path := filepath.Join(t.TempDir(), "db")
	d := openDurable(t, path, service.DefaultConfig(), 0)

	type target struct {
		symbol, interval, file, output string
		nearZero                       bool
	}
	targets := map[string]target{}
	n := 0
	for _, sym := range []string{"BTC/USD", "EUR/USD"} {
		for _, iv := range []string{"1min", "5min", "1h"} {
			for _, ind := range apiIndicators {
				for _, out := range ind.outputs {
					n++
					id := fmt.Sprintf("r%02d", n)
					cond := fmt.Sprintf(`{"left":{"indicator":{%s,"interval":%q,"output":%q}},"op":"gt","right":{"value":-1e18}}`, ind.spec, iv, out)
					d.create(t, streamRule(id, cond, sym))
					targets[id] = target{sym, iv, ind.file, out, ind.nearZero}
				}
			}
		}
	}
	stop := s.start(t, d)
	waitAlerts := func(want int) []string {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			got := storedAlerts(t, path)
			if len(got) >= want || time.Now().After(deadline) {
				return got
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	got := waitAlerts(len(targets))
	stop()
	if len(got) != len(targets) {
		t.Fatalf("%d alerts, want %d: %v", len(got), len(targets), d.engine.Warming())
	}
	worst := map[string]float64{}
	for _, a := range storedAlertList(t, path) {
		tg := targets[a.RuleID]
		var value float64
		for k, v := range a.Values {
			if k != service.FeedTimeKey {
				value = v
			}
		}
		iv, _ := domain.ParseInterval(tg.interval)
		feed := time.UnixMilli(int64(a.Values[service.FeedTimeKey])).UTC()
		closed := iv.Start(feed).Add(-iv.Dur)
		want := recorded(t, dir, tg.symbol, tg.interval, tg.file, tg.output, closed)
		diff := math.Abs(value - want)
		rel := diff / math.Abs(want)
		ok := rel <= 0.005
		if tg.nearZero {
			// Absolute, a millionth of the price.
			ok = ok || diff <= 1e-6*math.Abs(recorded(t, dir, tg.symbol, tg.interval, "sma", "sma", closed))
		}
		if !ok {
			t.Errorf("%s %s %s.%s at %s: %g, API %g", tg.symbol, tg.interval, tg.file, tg.output, closed.Format("15:04"), value, want)
		}
		if want != 0 {
			key := tg.file + "." + tg.output
			worst[key] = max(worst[key], rel)
		}
	}
	t.Logf("largest relative differences: %v", worst)

	// Two minutes idle, then a restart: all pairs warm up again, nothing repeats.
	_ = d.db.Close()
	s.clock.jumpTo(time.Date(2026, 12, 12, 9, 33, 58, 0, time.UTC))
	d = openDurable(t, path, service.DefaultConfig(), 1)
	defer func() { _ = d.db.Close() }()
	stop = s.start(t, d)
	deadline := time.Now().Add(20 * time.Second)
	for len(d.engine.Warming()) > 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // a few complete steps
	stop()
	if w := d.engine.Warming(); len(w) != 0 {
		t.Fatalf("still warming after the restart: %+v", w)
	}
	if again := storedAlerts(t, path); len(again) != len(targets) {
		t.Fatalf("%d alerts after the restart, want the same %d", len(again), len(targets))
	}

	s.credits.mu.Lock()
	defer s.credits.mu.Unlock()
	for m, c := range s.credits.perMin {
		if c > budget {
			t.Errorf("%d /time_series calls in the minute %s, budget %d", c, m.Format("15:04"), budget)
		}
	}
	if s.credits.rejected != 0 {
		t.Errorf("%d answers 429", s.credits.rejected)
	}
	t.Logf("calls per minute: %v", s.credits.perMin)
}

// storedAlertList reads every alert's rule, symbol and values from the file.
func storedAlertList(t *testing.T, path string) []alerts.Alert {
	t.Helper()
	db, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Read.Query(`SELECT rule_id, symbol, "values" FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []alerts.Alert
	for rows.Next() {
		var a alerts.Alert
		var values string
		if err := rows.Scan(&a.RuleID, &a.Symbol, &values); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(values), &a.Values); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
