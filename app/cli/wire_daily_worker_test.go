package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/app/condition"
	dailyworker "td-alerts/app/daily/worker"
	"td-alerts/app/marketdata/client"
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/platform/secret"
	"td-alerts/app/platform/sqlite"
	"td-alerts/internal/tdstub"
)

// vclock is a virtual clock that runs with the wall clock from a set point and can jump ahead.
type vclock struct {
	mu   sync.Mutex
	base time.Time // virtual time at realStart
	real time.Time
}

func newVClock(at time.Time) *vclock { return &vclock{base: at, real: time.Now()} }

func (c *vclock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base.Add(time.Since(c.real))
}

func (c *vclock) Set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base, c.real = at, time.Now()
}

func (c *vclock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.base = c.base.Add(d)
}

// jumpingClock is the limiter's clock over vc: a wait for credits jumps the virtual clock to its end
// at once, so a test spends no real time waiting for the next minute.
func jumpingClock(vc *vclock) marketdata.Clock {
	return marketdata.Clock{
		Now: vc.Now,
		AfterFunc: func(d time.Duration, f func()) func() bool {
			vc.Advance(d)
			go f()
			return func() bool { return false }
		},
	}
}

// samples loads the recorded samples, or skips the test when they are absent.
func samples(t *testing.T) *tdstub.Samples {
	t.Helper()
	dir := os.Getenv("TDALERTS_SAMPLES")
	if dir == "" {
		dir = "../../testdata/twelvedata"
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("samples directory %s is absent: %v", dir, err)
	}
	sm, err := tdstub.LoadSamples(dir)
	if err != nil {
		t.Fatal(err)
	}
	return sm
}

// liveDaily wires rules, market data over restURL and the live daily worker on dbPath, as serve
// does, with the clock and the budget given, and runs the worker until the returned stop is called.
func liveDaily(t *testing.T, dbPath, restURL string, vc *vclock, credits marketdata.Config) (*wiring, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.Config{BaseURL: restURL, APIKey: secret.Secret("test"), Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clock := jumpingClock(vc)
	md, err := marketdata.New(credits, c, marketdata.Options{Clock: &clock, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{}
	cfg.Daily.Worker.Concurrency = 4
	cfg.Daily.Worker.RetryAfter = 50 * time.Millisecond
	w := &wiring{cfg: cfg, store: liteStorage(db), marketData: md, logger: slog.New(slog.DiscardHandler)}
	if w.dailyData, err = marketdata.NewDaily(md, marketdata.DefaultDailyConfig()); err != nil {
		t.Fatal(err)
	}
	for _, wire := range []func(*wiring) error{wireStream, wireRules} {
		if err := wire(w); err != nil {
			t.Fatal(err)
		}
	}
	live := newDailyWorker(w, vc.Now)
	w.onRuleChange = append(w.onRuleChange, live.Wake)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("daily worker: %v", err)
			}
			_ = db.Close()
		})
	}
	t.Cleanup(stop)
	return w, stop
}

func cursor(t *testing.T, w *wiring, ruleID, symbol string) string {
	t.Helper()
	var d string
	err := w.store.read.QueryRow(`SELECT candle_date FROM daily_cursors WHERE rule_id = ? AND symbol = ?`, ruleID, symbol).Scan(&d)
	if err != nil {
		return ""
	}
	return d
}

// alertDates returns "rule date" for every stored alert, sorted.
func alertDates(t *testing.T, w *wiring) []string {
	t.Helper()
	rows, err := w.store.read.Query(`SELECT rule_id, triggered_at FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			t.Fatal(err)
		}
		ts := time.Unix(0, at).UTC()
		if !ts.Equal(ts.Truncate(24 * time.Hour)) {
			t.Errorf("triggered_at %s is not the candle's date", ts)
		}
		out = append(out, id+" "+ts.Format(time.DateOnly))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A new rule is checked at once on the latest closed candle; after a restart days later the worker
// walks only the candles after its cursor, with the alerts the backtest finds for them; a failed
// request on the way changes nothing; another restart repeats no alert.
func TestLiveDailyRulesOnTheStub(t *testing.T) {
	sm := samples(t)
	t0 := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC) // Thursday: the latest closed candle is 12-02
	t1 := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)
	vc := newVClock(t0)
	stub, err := tdstub.New(tdstub.Config{Samples: sm, Now: vc.Now, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(stub.Handler())
	t.Cleanup(srv.Close)
	credits := marketdata.DefaultConfig()
	credits.MaxAttempts = 1
	dbPath := filepath.Join(t.TempDir(), "db")
	ctx := context.Background()

	// Always true: it fires once, at creation, on 12-02 (active starts false), and never again.
	const always = `{"all":[{"left":{"price":{}},"op":"gt","right":{"value":0}},{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"gt","right":{"value":0}}]}`
	// Flips often: price around a short moving average.
	const flips = `{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"sma","interval":"1day","time_period":3}}}`

	w, stop := liveDaily(t, dbPath, srv.URL, vc, credits)
	alwaysID, err := w.rules.Create(ctx, "u1", "always", []string{"AAPL"}, json.RawMessage(always))
	if err != nil {
		t.Fatal(err)
	}
	flipsID, err := w.rules.Create(ctx, "u2", "flips", []string{"AAPL"}, json.RawMessage(flips))
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "both rules checked on 12-02", 5*time.Second, func() bool {
		return cursor(t, w, alwaysID, "AAPL") == "2026-12-02" && cursor(t, w, flipsID, "AAPL") == "2026-12-02"
	})
	atCreation := alertDates(t, w)
	if !slices.Contains(atCreation, alwaysID+" 2026-12-02") {
		t.Fatalf("alerts %v, want the always-true rule to fire on 12-02 at once", atCreation)
	}
	stop()

	// Days later, after a restart; the first request fails.
	vc.Set(t1)
	resp, err := http.Post(srv.URL+"/_stub/fault", "application/json", strings.NewReader(`{"fail_next":1}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("arming the fault: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	w, stop = liveDaily(t, dbPath, srv.URL, vc, credits)
	waitFor(t, "the rules walked to 12-11", 5*time.Second, func() bool {
		return cursor(t, w, alwaysID, "AAPL") == "2026-12-11" && cursor(t, w, flipsID, "AAPL") == "2026-12-11"
	})
	got := alertDates(t, w)

	// The expected alerts of the new candles 12-03..12-11: the same walk as the backtest, from the
	// state the rule had after its check on 12-02.
	bt, err := w.rules.Get(ctx, "u2", flipsID)
	if err != nil {
		t.Fatal(err)
	}
	cond, err := w.parser.Parse(bt.Condition)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := w.dailyData.Frames(ctx, "AAPL", cond.Operands(), 9, mddomain.Backtest)
	if err != nil {
		t.Fatal(err)
	}
	if got := frames[1].Date.Format(time.DateOnly); got != "2026-12-02" {
		t.Fatalf("frames start the day before %s, want 12-02", got)
	}
	// After its first check the rule is active exactly when it held on 12-02.
	want := slices.Clone(atCreation)
	active := false
	for i := 1; i < len(frames); i++ {
		holds := cond.Eval(frames[i-1].Frame, frames[i].Frame) == condition.True
		if i > 1 && holds && !active {
			want = append(want, flipsID+" "+frames[i].Date.Format(time.DateOnly))
		}
		active = holds
	}
	slices.Sort(want)
	if len(want) == len(atCreation) {
		t.Fatalf("the flipping rule fires on no new candle (%v); pick another rule", want)
	}
	if !slices.Equal(got, want) {
		t.Errorf("alerts after the restart %v, want %v", got, want)
	}
	stop()

	// One more restart at the same time: nothing new, nothing repeated.
	w, _ = liveDaily(t, dbPath, srv.URL, vc, credits)
	waitFor(t, "a pass over AAPL", 5*time.Second, func() bool { return !w.dailyData.Expires("AAPL").IsZero() })
	time.Sleep(100 * time.Millisecond)
	if again := alertDates(t, w); !slices.Equal(again, got) {
		t.Errorf("alerts after a second restart %v, want %v", again, got)
	}
}

// symbolAlias is a synthetic symbol that the stub serves as AAPL.
var symbolAlias = regexp.MustCompile(`^S\d+$`)

// aliasing serves synthetic symbols S0…S4999 as AAPL from the stub and counts the API calls per
// (virtual) minute, and the 429 answers.
type aliasing struct {
	next http.Handler
	now  func() time.Time
	mu   sync.Mutex
	per  map[time.Time]int
	r429 int
}

func (a *aliasing) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/_stub/") {
		q := r.URL.Query()
		if symbolAlias.MatchString(q.Get("symbol")) {
			q.Set("symbol", "AAPL")
			r.URL.RawQuery = q.Encode()
		}
		a.mu.Lock()
		a.per[a.now().Truncate(time.Minute)]++
		a.mu.Unlock()
	}
	rec := &statusRecorder{ResponseWriter: w}
	a.next.ServeHTTP(rec, r)
	if rec.status == http.StatusTooManyRequests {
		a.mu.Lock()
		a.r429++
		a.mu.Unlock()
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// 5000 daily symbols (500 rules of 100 users) are all checked within the configured budget: the
// daily calls of every minute stay under the budget minus the background reserve (plus the checks in
// flight across a minute boundary), the stub never answers 429, and a warm-up request made in the
// middle is served within its minute.
func TestLiveDailyThousandsOfSymbolsStayWithinTheBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("5000 symbols")
	}
	sm := samples(t)
	const symbols, budget = 5000, 300
	vc := newVClock(time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC))
	stub, err := tdstub.New(tdstub.Config{Samples: sm, Now: vc.Now, CreditLimit: budget, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	api := &aliasing{next: stub.Handler(), now: vc.Now, per: map[time.Time]int{}}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	credits := marketdata.DefaultConfig()
	credits.CreditsPerMinute = budget
	background := budget - credits.Reserve()

	w, _ := liveDaily(t, filepath.Join(t.TempDir(), "db"), srv.URL, vc, credits)
	ctx := context.Background()
	for r := range symbols / 10 {
		syms := make([]string, 10)
		for i := range syms {
			syms[i] = fmt.Sprintf("S%d", r*10+i)
		}
		if _, err := w.rules.Create(ctx, fmt.Sprintf("u%d", r%100), "rsi", syms, json.RawMessage(rsiDaily)); err != nil {
			t.Fatal(err)
		}
	}
	pairs := func() (n int) {
		if err := w.store.read.QueryRow(`SELECT count(*) FROM daily_cursors`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	waitFor(t, "a third of the symbols", 2*time.Minute, func() bool { return pairs() >= symbols/3 })
	start := vc.Now()
	if _, err := w.marketData.Get(ctx, mddomain.Request{Endpoint: "time_series",
		Params: map[string]string{"symbol": "BTC/USD", "interval": "1h", "outputsize": "10", "timezone": "UTC"}, Priority: mddomain.Warmup}); err != nil {
		t.Fatal(err)
	}
	if took := vc.Now().Sub(start); took > time.Minute {
		t.Errorf("a warm-up request during the daily load waited %s", took)
	}

	waitFor(t, "every symbol checked", 3*time.Minute, func() bool { return pairs() == symbols })
	api.mu.Lock()
	defer api.mu.Unlock()
	if api.r429 != 0 {
		t.Errorf("%d answers were 429", api.r429)
	}
	minutes := make([]time.Time, 0, len(api.per))
	for m := range api.per {
		minutes = append(minutes, m)
	}
	slices.SortFunc(minutes, time.Time.Compare)
	counts := make([]int, len(minutes))
	for i, m := range minutes {
		counts[i] = api.per[m]
		// The warm-up call may use the reserve; checks granted at the end of a minute may arrive in the next.
		if limit := background + 1 + w.cfg.Daily.Worker.Concurrency; counts[i] > limit {
			t.Errorf("minute %s: %d calls, want at most %d", m.Format(time.TimeOnly), counts[i], limit)
		}
	}
	if min := (symbols + background - 1) / background; len(minutes) < min {
		t.Errorf("%d symbols took %d minutes at %d daily calls a minute; want at least %d", symbols, len(minutes), background, min)
	}
	t.Logf("budget %d (daily %d): calls per minute %v", budget, background, counts)
}

func TestDailyWorkerConfig(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Daily.Worker; got != dailyworker.DefaultConfig() {
		t.Errorf("defaults: %+v", got)
	}
	cfg, err = loadConfig(withKey(map[string]string{"DAILY_CONCURRENCY": "8", "DAILY_RETRY_AFTER": "30s"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Daily.Worker; got.Concurrency != 8 || got.RetryAfter != 30*time.Second {
		t.Errorf("overrides: %+v", got)
	}
	_, err = loadConfig(withKey(map[string]string{"DAILY_CONCURRENCY": "0", "DAILY_RETRY_AFTER": "0s"}))
	if err == nil || !strings.Contains(err.Error(), "DAILY_CONCURRENCY") || !strings.Contains(err.Error(), "DAILY_RETRY_AFTER") {
		t.Errorf("err = %v, want both settings named", err)
	}
}
