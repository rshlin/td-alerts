package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/marketdata/client"
	"td-alerts/app/marketdata/domain"
	"td-alerts/app/marketdata/service"
)

// recordedAt is when the daily samples were recorded (a Saturday morning UTC).
var recordedAt = time.Date(2026, 12, 12, 9, 49, 30, 0, time.UTC)

// newDaily builds the daily cache over a client and a fake clock set to now.
func newDaily(t *testing.T, c service.Fetcher, now time.Time) (*service.Daily, *fakeClock) {
	t.Helper()
	fc := &fakeClock{now: now}
	cfg := service.DefaultConfig()
	cfg.CreditsPerMinute = 50
	cfg.MaxAttempts = 1
	clock := fc.clock()
	md, err := service.New(cfg, c, service.Options{Clock: &clock})
	if err != nil {
		t.Fatal(err)
	}
	d, err := service.NewDaily(md, service.DefaultDailyConfig())
	if err != nil {
		t.Fatal(err)
	}
	return d, fc
}

// stubDaily is the daily cache on the stub at the time of the recording.
func stubDaily(t *testing.T) *service.Daily {
	t.Helper()
	c, _ := stubClient(t, 50, func() time.Time { return recordedAt })
	d, _ := newDaily(t, c, recordedAt)
	return d
}

func load(t *testing.T, d *service.Daily, symbol string, keys ...condition.OperandKey) condition.Frame {
	t.Helper()
	f, err := d.Load(context.Background(), symbol, keys, time.Time{})
	if err != nil {
		t.Fatalf("load %s %v: %v", symbol, keys, err)
	}
	return f
}

func TestFieldFormsOnTheStub(t *testing.T) {
	d := stubDaily(t)
	const (
		short    = condition.OperandKey("statistics.valuations_metrics.trailing_pe")
		long     = condition.OperandKey("statistics.statistics.valuations_metrics.trailing_pe")
		earnings = condition.OperandKey("earnings.earnings.0.surprise_prc")
		noWrap   = condition.OperandKey("earnings.0.surprise_prc")
		missing  = condition.OperandKey("statistics.valuations_metrics.nope")
		object   = condition.OperandKey("statistics.valuations_metrics")
	)
	f := load(t, d, "AAPL", short, long, earnings, noWrap, missing, object)
	want := map[condition.OperandKey]condition.Value{
		short: condition.Of(38.02116), long: condition.Of(38.02116), earnings: condition.Of(6.06),
		noWrap: condition.None(), missing: condition.None(), object: condition.None(),
	}
	for k, v := range want {
		if f[k] != v {
			t.Errorf("%s = %+v, want %+v", k, f[k], v)
		}
	}
}

// The recorded SPY earnings are not empty, but the README says an ETF has no earnings. Other fields of
// the ETF still work.
func TestEarningsOfAnETFAreAbsent(t *testing.T) {
	raw, err := os.ReadFile(samplesDir(t) + "/fundamentals/SPY/earnings.json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"surprise_prc":13.45`) {
		t.Fatal("the SPY earnings recording is expected to be non-empty")
	}
	d := stubDaily(t)
	const (
		surprise = condition.OperandKey("earnings.earnings.0.surprise_prc")
		pe       = condition.OperandKey("statistics.valuations_metrics.trailing_pe")
	)
	f := load(t, d, "SPY", surprise, pe, "price")
	if f[surprise] != condition.None() {
		t.Errorf("SPY earnings = %+v, want absent", f[surprise])
	}
	if f[pe] != condition.Of(21.530834) {
		t.Errorf("SPY trailing_pe = %+v", f[pe])
	}
	if f["price"] != condition.Of(705.28998) {
		t.Errorf("SPY price = %+v, want the close of 2026-12-11", f["price"])
	}
}

// 404 (no earnings for crypto, an unknown symbol) is absent, not an error.
func TestNoDataIsAbsent(t *testing.T) {
	d := stubDaily(t)
	f := load(t, d, "BTC/USD", "earnings.earnings.0.surprise_prc")
	if f["earnings.earnings.0.surprise_prc"] != condition.None() {
		t.Errorf("BTC/USD earnings = %+v", f["earnings.earnings.0.surprise_prc"])
	}
	f = load(t, d, "NOPE", "price", "statistics.valuations_metrics.trailing_pe")
	if f["price"] != condition.None() || f["statistics.valuations_metrics.trailing_pe"] != condition.None() {
		t.Errorf("unknown symbol = %+v", f)
	}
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

// recorded reads a recorded daily indicator answer: output → date → value.
func recorded(t *testing.T, file string) map[string]map[string]float64 {
	t.Helper()
	raw, err := os.ReadFile(samplesDir(t) + "/daily/AAPL/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Values []map[string]string `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]float64{}
	for _, row := range doc.Values {
		for k, v := range row {
			if k == "datetime" {
				continue
			}
			var f float64
			if _, err := fmt.Sscan(v, &f); err != nil {
				t.Fatal(err)
			}
			if out[k] == nil {
				out[k] = map[string]float64{}
			}
			out[k][row["datetime"]] = f
		}
	}
	return out
}

// within is the tolerance of task 2a: 1e-4 relative, or an absolute floor (1e-4 for roc in percent,
// 1e-5 otherwise) for values near zero that the API prints in single precision.
func within(got, want, floor float64) bool {
	d := math.Abs(got - want)
	return d <= floor || d <= 1e-4*math.Abs(want)
}

// The six local indicators come from the daily series and match the recorded API answers; bbands with
// ma_type EMA and adx come from their endpoints.
func TestDailyIndicatorsMatchTheRecordedAPI(t *testing.T) {
	d := stubDaily(t)
	cases := []struct {
		file, output string
		key          condition.OperandKey
	}{
		{"sma.json", "sma", "sma(1day,series_type=close,time_period=20)"},
		{"ema.json", "ema", "ema(1day,series_type=close,time_period=9)"},
		{"rsi.json", "rsi", "rsi(1day,series_type=close,time_period=14)"},
		{"roc.json", "roc", "roc(1day,series_type=close,time_period=9)"},
		{"macd.json", "macd", "macd(1day,fast_period=12,series_type=close,signal_period=9,slow_period=26)"},
		{"macd.json", "macd_signal", "macd.macd_signal(1day,fast_period=12,series_type=close,signal_period=9,slow_period=26)"},
		{"macd.json", "macd_hist", "macd.macd_hist(1day,fast_period=12,series_type=close,signal_period=9,slow_period=26)"},
		{"bbands.json", "upper_band", "bbands.upper_band(1day,ma_type=SMA,sd=2,series_type=close,time_period=20)"},
		{"bbands.json", "middle_band", "bbands.middle_band(1day,ma_type=SMA,sd=2,series_type=close,time_period=20)"},
		{"bbands.json", "lower_band", "bbands.lower_band(1day,ma_type=SMA,sd=2,series_type=close,time_period=20)"},
		{"bbands_ema.json", "upper_band", "bbands.upper_band(1day,ma_type=EMA,sd=2,series_type=close,time_period=20)"},
		{"adx.json", "adx", "adx(1day,time_period=14)"},
	}
	keys := make([]condition.OperandKey, len(cases))
	for i, c := range cases {
		keys[i] = c.key
	}
	const days = 55
	frames, err := d.Frames(context.Background(), "AAPL", keys, days, domain.Backtest)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != days || frames[days-1].Date != time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) {
		t.Fatalf("%d frames ending %v, want %d ending 2026-12-11", len(frames), frames[len(frames)-1].Date, days)
	}
	for _, c := range cases {
		want := recorded(t, c.file)[c.output]
		floor := 1e-5
		if c.output == "roc" {
			floor = 1e-4
		}
		matched := 0
		for _, f := range frames {
			w, ok := want[f.Date.Format(time.DateOnly)]
			if !ok {
				continue
			}
			got := f.Frame[c.key]
			if got.State != condition.Present || !within(got.Number, w, floor) {
				t.Errorf("%s on %s = %+v, want %v", c.key, f.Date.Format(time.DateOnly), got, w)
			}
			matched++
		}
		if matched < days {
			t.Errorf("%s: %d dates matched, want %d", c.key, matched, days)
		}
	}
}

// fakeAPI is an httptest Twelve Data that serves a daily series made of the given dates and counts calls.
type fakeAPI struct {
	mu    sync.Mutex
	dates []string // newest first
	meta  string
	calls map[string]int
	fail  bool
	body  map[string]string // endpoint → raw body for anything that is not time_series
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	endpoint := strings.Trim(r.URL.Path, "/")
	f.calls[endpoint]++
	if f.fail {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":500,"message":"down","status":"error"}`))
		return
	}
	if b, ok := f.body[endpoint]; ok {
		_, _ = w.Write([]byte(b))
		return
	}
	rows := make([]string, len(f.dates))
	for i, d := range f.dates {
		rows[i] = fmt.Sprintf(`{"datetime":"%s","open":"1","high":"2","low":"0.5","close":"%d"}`, d, 100+len(f.dates)-i)
	}
	_, _ = fmt.Fprintf(w, `{"meta":%s,"values":[%s],"status":"ok"}`, f.meta, strings.Join(rows, ","))
}

func (f *fakeAPI) count(endpoint string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[endpoint]
}

func (f *fakeAPI) setDates(dates ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dates = dates
}

const (
	nyMeta     = `{"symbol":"AAPL","interval":"1day","exchange_timezone":"America/New_York","type":"Common Stock"}`
	cryptoMeta = `{"symbol":"BTC/USD","interval":"1day","type":"Digital Currency"}`
)

func startFake(t *testing.T, meta string, dates ...string) (*fakeAPI, service.Fetcher) {
	t.Helper()
	f := &fakeAPI{meta: meta, dates: dates, calls: map[string]int{}, body: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{BaseURL: srv.URL, APIKey: "test", Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func lastDate(t *testing.T, d *service.Daily, symbol string) string {
	t.Helper()
	bars, err := d.DailySeries(context.Background(), symbol, 5, domain.Backtest)
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) == 0 {
		return ""
	}
	return bars[len(bars)-1].Start.Format(time.DateOnly)
}

// The open bar is dropped until its close: 00:00 UTC for crypto, 16:15 New York for an exchange, in
// summer (EDT, 20:15 UTC) and in winter (EST, 21:15 UTC).
func TestOpenBarIsDroppedUntilItsClose(t *testing.T) {
	cases := []struct {
		name, symbol, meta string
		dates              []string
		closeAt            time.Time
		before, after      string
	}{
		{"crypto", "BTC/USD", cryptoMeta, []string{"2026-12-12", "2026-12-11"},
			time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC), "2026-12-11", "2026-12-12"},
		{"NY winter", "AAPL", nyMeta, []string{"2026-12-11", "2026-12-10"},
			time.Date(2026, 12, 11, 21, 15, 0, 0, time.UTC), "2026-12-10", "2026-12-11"},
		{"NY summer", "AAPL", nyMeta, []string{"2026-07-01", "2026-06-30"},
			time.Date(2026, 7, 1, 20, 15, 0, 0, time.UTC), "2026-06-30", "2026-07-01"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, api := startFake(t, c.meta, c.dates...)
			d, _ := newDaily(t, api, c.closeAt.Add(-time.Second))
			if got := lastDate(t, d, c.symbol); got != c.before {
				t.Errorf("a second before the close: last bar %s, want %s", got, c.before)
			}
			d, _ = newDaily(t, api, c.closeAt)
			if got := lastDate(t, d, c.symbol); got != c.after {
				t.Errorf("at the close: last bar %s, want %s", got, c.after)
			}
		})
	}
}

// While the expected bar is missing the answer is cached for 2 min, three times; then the cache re-checks
// hourly, so a market holiday does not burn credits. When the bar comes, the answer lasts to the next close.
func TestMissingBarShortCacheThenHourly(t *testing.T) {
	// Thursday 2026-11-26 (Thanksgiving): the 2026-11-26 bar never comes.
	api, c := startFake(t, nyMeta, "2026-11-25", "2026-11-24")
	start := time.Date(2026, 11, 26, 21, 30, 0, 0, time.UTC)
	d, fc := newDaily(t, c, start)
	steps := []struct {
		advance time.Duration
		calls   int
	}{
		{0, 1},                // first fetch: bar missing, short cache 1
		{time.Minute, 1},      // cached
		{time.Minute, 2},      // retry 1
		{2 * time.Minute, 3},  // retry 2
		{2 * time.Minute, 4},  // retry 3: still missing, so hourly from now
		{2 * time.Minute, 4},  // cached
		{50 * time.Minute, 4}, // still within the hour
		{10 * time.Minute, 5}, // hourly re-check
		{30 * time.Minute, 5},
		{30 * time.Minute, 6},
	}
	for i, s := range steps {
		fc.Advance(s.advance)
		lastDate(t, d, "AAPL")
		if got := api.count("time_series"); got != s.calls {
			t.Fatalf("step %d at %s: %d calls, want %d", i, fc.clock().Now().Format(time.TimeOnly), got, s.calls)
		}
	}

	// Friday after the close the next bar is there: fetched in the settle window it is short-cached once,
	// then it lasts until Monday's close.
	api.setDates("2026-11-27", "2026-11-25", "2026-11-24")
	fc.Advance(time.Date(2026, 11, 27, 21, 16, 0, 0, time.UTC).Sub(fc.clock().Now()))
	if got := lastDate(t, d, "AAPL"); got != "2026-11-27" {
		t.Fatalf("last bar %s", got)
	}
	calls := api.count("time_series")
	fc.Advance(2 * time.Minute)
	lastDate(t, d, "AAPL") // 21:18: still in the settle window, short again
	fc.Advance(2 * time.Minute)
	lastDate(t, d, "AAPL") // 21:20: settled, cached until Monday 2026-11-30 21:15 UTC
	if got := api.count("time_series"); got != calls+2 {
		t.Fatalf("%d calls after the bar came, want %d", got, calls+2)
	}
	fc.Advance(71*time.Hour + 50*time.Minute) // Monday 21:10 UTC
	lastDate(t, d, "AAPL")
	if got := api.count("time_series"); got != calls+2 {
		t.Fatalf("refetched before the next close: %d calls", got)
	}
	fc.Advance(10 * time.Minute)
	lastDate(t, d, "AAPL")
	if got := api.count("time_series"); got != calls+3 {
		t.Fatalf("no refetch after the next close: %d calls", got)
	}
}

// Numbers and numeric strings are values; null, text, objects and indexes out of range are absent.
func TestFieldValuesFromTheResponse(t *testing.T) {
	api, c := startFake(t, nyMeta, "2026-12-11")
	api.body["statistics"] = `{"meta":{"symbol":"X"},"statistics":{"a":{"num":1.5,"str":" 2.25 ","null":null,"text":"n/a","inf":"Inf","list":[{"v":"7"}]}}}`
	api.body["income_statement"] = `{"income_statement":[{"sales":10},{"sales":"20"}]}`
	api.body["price_target"] = `{"code":403,"message":"available with another plan","status":"error"}`
	d, _ := newDaily(t, c, recordedAt)
	want := map[condition.OperandKey]condition.Value{
		"statistics.a.num":                           condition.Of(1.5),
		"statistics.statistics.a.str":                condition.Of(2.25),
		"statistics.a.null":                          condition.None(),
		"statistics.a.text":                          condition.None(),
		"statistics.a.inf":                           condition.None(),
		"statistics.a.list.0.v":                      condition.Of(7),
		"statistics.a.list.1.v":                      condition.None(),
		"statistics.a.list.-1.v":                     condition.None(),
		"income_statement.income_statement.1.sales":  condition.Of(20),
		"income_statement.income_statement.00.sales": condition.None(),
		"income_statement.1.sales":                   condition.None(),
		"price_target.price_target.average":          condition.None(),
	}
	keys := make([]condition.OperandKey, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	f, err := d.Load(context.Background(), "X", keys, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range want {
		if f[k] != v {
			t.Errorf("%s = %+v, want %+v", k, f[k], v)
		}
	}
	// One call per endpoint, then the 20 h cache.
	if _, err := d.Load(context.Background(), "X", keys, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if api.count("statistics") != 1 || api.count("income_statement") != 1 {
		t.Errorf("calls: statistics %d, income_statement %d", api.count("statistics"), api.count("income_statement"))
	}
}

// A failed request is an error, never a value: the caller treats it as unknown.
func TestFailedRequestIsAnError(t *testing.T) {
	api, c := startFake(t, nyMeta, "2026-12-11")
	api.fail = true
	d, _ := newDaily(t, c, recordedAt)
	_, err := d.Load(context.Background(), "AAPL", []condition.OperandKey{"price"}, time.Time{})
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("err %v, want unavailable", err)
	}
}

// Load picks the latest closed bar on or before asOf; news keys are left unknown for the caller.
func TestLoadAsOf(t *testing.T) {
	_, c := startFake(t, cryptoMeta, "2026-12-12", "2026-12-11", "2026-12-10", "2026-12-09")
	d, _ := newDaily(t, c, recordedAt)
	f, err := d.Load(context.Background(), "BTC/USD", []condition.OperandKey{"price", "news"},
		time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	// Closes are 100+position from the oldest: 2026-12-09 → 101, 2026-12-10 → 102.
	if f["price"] != condition.Of(102) {
		t.Errorf("price %+v, want the close of 2026-12-10", f["price"])
	}
	if _, ok := f["news"]; ok {
		t.Errorf("news must be left to the caller, got %+v", f["news"])
	}
	f, err = d.Load(context.Background(), "BTC/USD", []condition.OperandKey{"price"}, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC))
	if err != nil || f["price"] != condition.None() {
		t.Errorf("before the history: %+v %v, want absent", f, err)
	}
	if _, err := d.Load(context.Background(), "BTC/USD", []condition.OperandKey{"rsi(5min,series_type=close,time_period=14)"}, time.Time{}); err == nil {
		t.Error("an intraday indicator must be an error")
	}
}

func TestDailyConfigValidate(t *testing.T) {
	if err := service.DefaultDailyConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	err := service.DailyConfig{ShortRetries: -1, Settle: -1}.Validate()
	for _, name := range []string{"SHORT_CACHE", "SHORT_RETRIES", "RECHECK", "SETTLE", "FUNDAMENTALS_TTL"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("error %v does not name %s", err, name)
		}
	}
}

// firstKeyOf is the first key of the newest row of a recorded answer other than datetime, in document order.
func firstKeyOf(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(samplesDir(t) + "/daily/AAPL/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Values []json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(doc.Values[0]))
	_, _ = dec.Token()
	for dec.More() {
		tok, _ := dec.Token()
		if k := tok.(string); k != "datetime" {
			return k
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("no output key")
	return ""
}

// An API-computed multi-line indicator without output reads the first line of the answer.
func TestDefaultLineOfAnAPIIndicator(t *testing.T) {
	d := stubDaily(t)
	const params = "(1day,fast_k_period=14,slow_d_period=3,slow_dma_type=SMA,slow_k_period=1,slow_kma_type=SMA)"
	first := firstKeyOf(t, "stoch.json")
	def := condition.OperandKey("stoch.*" + params)
	explicit := condition.OperandKey("stoch." + first + params)
	f := load(t, d, "AAPL", def, explicit)
	if f[def].State != condition.Present || f[def] != f[explicit] {
		t.Errorf("default line = %+v, %s = %+v", f[def], first, f[explicit])
	}
	want := recorded(t, "stoch.json")[first]["2026-12-11"]
	if !within(f[def].Number, want, 1e-5) {
		t.Errorf("default line = %v, recorded %s = %v", f[def].Number, first, want)
	}
}

// adxBody is an /adx answer over dates, newest first.
func adxBody(dates ...string) string {
	rows := make([]string, len(dates))
	for i, d := range dates {
		rows[i] = fmt.Sprintf(`{"datetime":"%s","adx":"%d"}`, d, 20+len(dates)-i)
	}
	return fmt.Sprintf(`{"meta":%s,"values":[%s],"status":"ok"}`, nyMeta, strings.Join(rows, ","))
}

// A cached API indicator whose newest date is before the series' last candle is refetched: a series
// refreshed with a new candle (here by a longer period) must not read a stale indicator as absent.
func TestStaleIndicatorCacheIsRefetched(t *testing.T) {
	// Thanksgiving 2026-11-26: the bar is missing, both answers are short-cached.
	api, c := startFake(t, nyMeta, "2026-11-25", "2026-11-24", "2026-11-23")
	api.body["adx"] = adxBody("2026-11-25", "2026-11-24", "2026-11-23")
	d, fc := newDaily(t, c, time.Date(2026, 11, 26, 21, 30, 0, 0, time.UTC))
	const adx = condition.OperandKey("adx(1day,time_period=14)")
	if f := load(t, d, "AAPL", adx); f[adx] != condition.Of(23) {
		t.Fatalf("adx %+v, want 23 for 2026-11-25", f[adx])
	}

	// A minute later the bar is there; a longer period refetches the series, the adx cache is still valid.
	api.mu.Lock()
	api.dates = []string{"2026-11-26", "2026-11-25", "2026-11-24", "2026-11-23"}
	api.body["adx"] = adxBody("2026-11-26", "2026-11-25", "2026-11-24", "2026-11-23")
	api.mu.Unlock()
	fc.Advance(time.Minute)
	long := condition.OperandKey("sma(1day,series_type=close,time_period=200)")
	f := load(t, d, "AAPL", adx, long)
	if got := api.count("adx"); got != 2 {
		t.Errorf("adx calls %d, want 2 (refetched)", got)
	}
	if f[adx] != condition.Of(24) {
		t.Errorf("adx %+v, want 24 for 2026-11-26", f[adx])
	}
}
