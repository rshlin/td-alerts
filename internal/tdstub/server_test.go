package tdstub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	samplesOnce sync.Once
	samples     *Samples
	samplesDir  string
	samplesErr  error
)

// loadTestSamples loads the recorded samples once; tests are skipped when they are absent.
func loadTestSamples(t *testing.T) *Samples {
	t.Helper()
	samplesOnce.Do(func() {
		samplesDir = os.Getenv("TDALERTS_SAMPLES")
		if samplesDir == "" {
			samplesDir = filepath.Join("..", "..", DefaultSamplesDir)
		}
		if _, err := os.Stat(filepath.Join(samplesDir, "index.json")); err != nil {
			samplesErr = err
			return
		}
		samples, samplesErr = LoadSamples(samplesDir)
	})
	if samples == nil {
		if errors.Is(samplesErr, fs.ErrNotExist) {
			t.Skipf("recorded samples not found in %s (set TDALERTS_SAMPLES): %v", samplesDir, samplesErr)
		}
		t.Fatalf("load samples: %v", samplesErr)
	}
	return samples
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); defer c.mu.Unlock(); c.t = t }

// newServer builds a stub whose recorded clock reads rec (shift 0 unless given).
func newServer(t *testing.T, rec time.Time, shift time.Duration) (*Server, *clock) {
	t.Helper()
	clk := &clock{t: rec.Add(shift)}
	srv, err := New(Config{Samples: loadTestSamples(t), Shift: shift, Now: clk.now, Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	return srv, clk
}

func afterRecording(t *testing.T) time.Time {
	return loadTestSamples(t).RecordingEnd().Add(3 * time.Hour)
}

func do(srv *Server, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "apikey test")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

func get(t *testing.T, srv *Server, target string) map[string]any {
	t.Helper()
	rr := do(srv, http.MethodGet, target, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", target, rr.Code, rr.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return out
}

func values(t *testing.T, doc map[string]any) []map[string]any {
	t.Helper()
	raw, _ := doc["values"].([]any)
	out := make([]map[string]any, len(raw))
	for i, v := range raw {
		out[i] = v.(map[string]any)
	}
	return out
}

func datetimes(rows []map[string]any) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r["datetime"].(string)
	}
	return out
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	ts, err := parseTime(s)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func readRecorded(t *testing.T, file string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(samplesDir, file))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRecordedResponsesRoundTrip(t *testing.T) {
	loadTestSamples(t)
	srv, _ := newServer(t, afterRecording(t), 0)
	var index []indexEntry
	b, err := os.ReadFile(filepath.Join(samplesDir, "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &index); err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range index {
		if e.Status != 200 || strings.HasPrefix(e.File, "stream/") || strings.HasPrefix(e.File, "quirks/") {
			continue
		}
		q := url.Values{}
		for k, v := range e.Params {
			q.Set(k, strings.TrimSuffix(strings.TrimSpace(fmtParam(v)), ".0"))
		}
		t.Run(e.File, func(t *testing.T) {
			rr := do(srv, http.MethodGet, "/"+e.Endpoint+"?"+q.Encode(), "")
			if rr.Code != http.StatusOK {
				t.Fatalf("status %d: %.200s", rr.Code, rr.Body)
			}
			var got any
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if want := readRecorded(t, e.File); !reflect.DeepEqual(got, any(want)) {
				t.Errorf("response differs from the recorded %s", e.File)
			}
		})
		checked++
	}
	if checked < 100 {
		t.Errorf("round-tripped only %d recorded responses", checked)
	}
}

func fmtParam(v any) string {
	b, _ := json.Marshal(v)
	return strings.Trim(string(b), `"`)
}

func TestRecordedErrors(t *testing.T) {
	srv, _ := newServer(t, afterRecording(t), 0)
	recorded := func(file string) string {
		b, err := os.ReadFile(filepath.Join(samplesDir, "errors", file))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	req := func(target, auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, target, nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, r)
		return rr
	}
	for _, c := range []struct {
		name, target, auth, file string
		status                   int
	}{
		{"no key", "/time_series?symbol=AAPL&interval=1day", "", "bad_key.json", 401},
		{"empty key", "/time_series?symbol=AAPL", "apikey ", "bad_key.json", 401},
		{"wrong scheme", "/time_series?symbol=AAPL", "Bearer x", "bad_key.json", 401},
		{"unknown symbol", "/time_series?symbol=NOPE12345&interval=1day", "apikey k", "unknown_symbol.json", 404},
		{"unknown symbol earnings", "/earnings?symbol=NOPE12345", "apikey k", "unknown_symbol_earnings.json", 404},
		{"missing symbol", "/time_series?interval=1day", "apikey k", "unknown_symbol.json", 404},
		{"unknown endpoint", "/nope?symbol=AAPL", "apikey k", "unknown_endpoint.txt", 404},
	} {
		t.Run(c.name, func(t *testing.T) {
			rr := req(c.target, c.auth)
			if rr.Code != c.status || rr.Body.String() != recorded(c.file) {
				t.Errorf("got %d %.150s, want %d %.150s", rr.Code, rr.Body, c.status, recorded(c.file))
			}
		})
	}
	// Bad interval and bad period keep the recorded text; meta follows the request.
	rr := req("/time_series?symbol=AAPL&interval=13min", "apikey k")
	if rr.Code != 400 || rr.Body.String() != recorded("bad_interval.json") {
		t.Errorf("bad interval: %d %s", rr.Code, rr.Body)
	}
	rr = req("/rsi?symbol=AAPL&interval=1day&time_period=0", "apikey k")
	if rr.Code != 400 || rr.Body.String() != recorded("bad_parameter.json") {
		t.Errorf("bad period: %d %s", rr.Code, rr.Body)
	}
	rr = req("/sma?symbol=MSFT&interval=7min", "apikey k")
	if rr.Code != 400 || !strings.Contains(rr.Body.String(), "provided: 7min.") || !strings.Contains(rr.Body.String(), `"symbol":"MSFT"`) {
		t.Errorf("bad interval echo: %d %s", rr.Code, rr.Body)
	}
}

func TestOneMinuteBarPublication(t *testing.T) {
	sm := loadTestSamples(t)
	base := sm.RecordingEnd().Add(-6 * time.Hour).Truncate(time.Hour)
	bar := base.Add(7 * time.Minute) // the bar [base+7m, base+8m)
	closeAt := bar.Add(time.Minute)
	delay := PublishDelay("BTC/USD", bar)
	if delay < 20*time.Second || delay > 56*time.Second {
		t.Fatalf("delay %s", delay)
	}
	newest := func(rec time.Time) string {
		srv, _ := newServer(t, rec, 0)
		rows := values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=1min&timezone=UTC&outputsize=1"))
		return rows[0]["datetime"].(string)
	}
	if got, want := newest(closeAt.Add(delay-time.Second)), bar.Add(-time.Minute).Format(dateTimeLayout); got != want {
		t.Errorf("one second before publication the newest bar is %s, want %s", got, want)
	}
	if got, want := newest(closeAt.Add(delay)), bar.Format(dateTimeLayout); got != want {
		t.Errorf("at publication the newest bar is %s, want %s", got, want)
	}
	// An open bar never shows: just after the open of the next minute the newest is still not that minute.
	if got := newest(closeAt.Add(time.Second)); got >= closeAt.Format(dateTimeLayout) {
		t.Errorf("open 1min bar served: newest %s at %s", got, closeAt.Add(time.Second))
	}
}

func TestNoFutureData(t *testing.T) {
	sm := loadTestSamples(t)
	shift := 48 * time.Hour
	start := sm.RecordingEnd().Add(-22 * time.Hour)
	for i := range 40 {
		rec := start.Add(time.Duration(i)*7*time.Minute + 13*time.Second)
		srv, _ := newServer(t, rec, shift)
		out := rec.Add(shift)
		for _, p := range []struct{ target, what string }{
			{"/time_series?symbol=BTC/USD&interval=1min&timezone=UTC&outputsize=20", "1min"},
			{"/time_series?symbol=BTC/USD&interval=5min&timezone=UTC&outputsize=20", "5min"},
			{"/time_series?symbol=EUR/USD&interval=1h&timezone=UTC&outputsize=20", "1h"},
			{"/rsi?symbol=BTC/USD&interval=5min&timezone=UTC&outputsize=20", "5min rsi"},
			{"/macd?symbol=BTC/USD&interval=1min&timezone=UTC&outputsize=20", "1min macd"},
		} {
			rows := values(t, get(t, srv, p.target))
			if len(rows) == 0 {
				t.Fatalf("%s at %s: no rows", p.what, rec)
			}
			for _, r := range rows {
				if ts := mustTime(t, r["datetime"].(string)); ts.After(out) {
					t.Errorf("%s: row %s starts after now %s", p.what, ts, out)
				}
			}
		}
	}
}

func TestOpenBarsAreBuiltFromElapsedMinutes(t *testing.T) {
	sm := loadTestSamples(t)
	barStart := sm.RecordingEnd().Add(-8 * time.Hour).Truncate(time.Hour).Add(30 * time.Minute)
	rec := barStart.Add(3*time.Minute + 40*time.Second)
	srv, _ := newServer(t, rec, 0)
	minutes := values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=1min&timezone=UTC&outputsize=5000"))
	var inBar []map[string]any // newest first
	for _, m := range minutes {
		if ts := mustTime(t, m["datetime"].(string)); !ts.Before(barStart) {
			inBar = append(inBar, m)
		}
	}
	if len(inBar) < 2 || len(inBar) > 3 {
		t.Fatalf("expected 2 or 3 elapsed minutes in the open bar, got %d", len(inBar))
	}
	bar := values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=5min&timezone=UTC&outputsize=3"))[0]
	if bar["datetime"] != barStart.Format(dateTimeLayout) {
		t.Fatalf("newest 5min bar %v, want the open bar %s", bar["datetime"], barStart)
	}
	hi, lo := inBar[0]["high"], inBar[0]["low"]
	for _, m := range inBar {
		if parseF(m["high"]) > parseF(hi) {
			hi = m["high"]
		}
		if parseF(m["low"]) < parseF(lo) {
			lo = m["low"]
		}
	}
	want := map[string]any{"datetime": barStart.Format(dateTimeLayout), "open": inBar[len(inBar)-1]["open"], "high": hi, "low": lo, "close": inBar[0]["close"]}
	if !reflect.DeepEqual(bar, want) {
		t.Errorf("open 5min bar %v, want the aggregation %v", bar, want)
	}
	// The open 1h bar is built the same way, and its indicator row is served too.
	hour := values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=1h&timezone=UTC&outputsize=1"))[0]
	if hour["datetime"] != barStart.Truncate(time.Hour).Format(dateTimeLayout) {
		t.Errorf("newest 1h bar %v", hour["datetime"])
	}
	if hour["close"] != inBar[0]["close"] {
		t.Errorf("open 1h close %v is not the close of the newest elapsed minute %v", hour["close"], inBar[0]["close"])
	}
	rsi := values(t, get(t, srv, "/rsi?symbol=BTC/USD&interval=5min&timezone=UTC&outputsize=1"))[0]
	if rsi["datetime"] != barStart.Format(dateTimeLayout) {
		t.Errorf("newest 5min rsi row %v, want the open bar %s", rsi["datetime"], barStart)
	}
}

func parseF(v any) float64 {
	f, _ := strconv.ParseFloat(v.(string), 64)
	return f
}

func TestDailySeriesIncludesTodaysOpenBar(t *testing.T) {
	srv, _ := newServer(t, afterRecording(t), 0)
	rows := values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=1day&timezone=UTC&outputsize=2"))
	if rows[0]["datetime"] != "2026-12-12" {
		t.Errorf("newest daily bar %v, want today's open bar 2026-12-12", rows[0]["datetime"])
	}
}

func TestStableShiftAcrossRestart(t *testing.T) {
	loadTestSamples(t)
	cutoff := time.Now().UTC().Add(-time.Hour).Format(dateTimeLayout)
	var first, second string
	for i, dst := range []*string{&first, &second} {
		addr, stop := startRun(t, "-data", samplesDir, "-shift", "48h")
		resp, err := http.DefaultClient.Do(authRequest(t, "http://"+addr+"/time_series?symbol=BTC/USD&interval=1min&timezone=UTC&outputsize=5&end_date="+url.QueryEscape(cutoff)))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		stop()
		*dst = string(b)
		if i == 0 && !strings.Contains(string(b), `"datetime"`) {
			t.Fatalf("no rows: %s", b)
		}
	}
	if first != second {
		t.Errorf("history moved across a restart:\n%s\n%s", first, second)
	}
}

func authRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "apikey test")
	return req
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// startRun runs the stub like cmd/tdstub does and returns its address and a stop function.
func startRun(t *testing.T, args ...string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	logs := &syncBuffer{}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, append([]string{"-addr", "127.0.0.1:0"}, args...), logs) }()
	var addr string
	for range 200 {
		if _, rest, ok := strings.Cut(logs.String(), "addr="); ok {
			addr, _, _ = strings.Cut(rest, " ")
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if addr == "" {
		cancel()
		t.Fatalf("stub did not start: %s", logs)
	}
	if want := "shift=48h0m0s"; strings.Contains(strings.Join(args, " "), "48h") && !strings.Contains(logs.String(), want) {
		t.Errorf("log lacks %q: %s", want, logs)
	}
	return addr, func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
}

func TestRunComputesAndPrintsShift(t *testing.T) {
	loadTestSamples(t)
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, []string{"-addr", "127.0.0.1:0", "-data", samplesDir}, logs) }()
	for range 200 {
		if strings.Contains(logs.String(), "listening") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want := ComputeShift(time.Now(), loadTestSamples(t).RecordingEnd()).String()
	if !strings.Contains(logs.String(), "shift="+want) || !strings.Contains(logs.String(), "addr=127.0.0.1:") {
		t.Errorf("log lacks the computed shift %s and the port: %s", want, logs)
	}
	if !strings.Contains(logs.String(), "rest=http://127.0.0.1:") || !strings.Contains(logs.String(), "ws=ws://127.0.0.1:") {
		t.Errorf("log lacks the REST and WebSocket URLs: %s", logs)
	}
	if err := Run(context.Background(), []string{"-data", samplesDir, "-ws-release-delay", "1s", "-shift", "90m"}, io.Discard); err == nil {
		t.Error("a shift that is not whole hours must be refused")
	}
}

func TestCreditLimit(t *testing.T) {
	sm := loadTestSamples(t)
	minute := time.Date(2026, 12, 12, 10, 0, 5, 0, time.UTC)
	clk := &clock{t: minute}
	srv, err := New(Config{Samples: sm, Now: clk.now, Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	target := "/time_series?symbol=AAPL&interval=1day&outputsize=1"
	for i := 1; i <= 610; i++ {
		rr := do(srv, http.MethodGet, target, "")
		if rr.Code != 200 {
			t.Fatalf("call %d: %d", i, rr.Code)
		}
		if got := rr.Header().Get("api-credits-used"); got != itoa(i) {
			t.Fatalf("call %d: api-credits-used %s", i, got)
		}
		if got := rr.Header().Get("api-credits-left"); got != itoa(610-i) {
			t.Fatalf("call %d: api-credits-left %s", i, got)
		}
	}
	rr := do(srv, http.MethodGet, target, "")
	if rr.Code != 429 || !strings.Contains(rr.Body.String(), `"code":429`) || !strings.Contains(rr.Body.String(), `"status":"error"`) ||
		!strings.Contains(rr.Body.String(), "611 API credits were used") || rr.Header().Get("api-credits-left") != "0" {
		t.Errorf("call 611: %d %s %v", rr.Code, rr.Body, rr.Header())
	}
	clk.set(minute.Add(time.Minute))
	if rr := do(srv, http.MethodGet, target, ""); rr.Code != 200 || rr.Header().Get("api-credits-used") != "1" {
		t.Errorf("next minute: %d used=%s", rr.Code, rr.Header().Get("api-credits-used"))
	}
}

func TestForexDatetimesShiftBy11HoursWithoutTimezone(t *testing.T) {
	srv, _ := newServer(t, afterRecording(t), 0)
	for _, c := range []struct{ interval, file string }{
		{"1min", "quirks/EUR-USD_1min_no_timezone.json"},
		{"1h", "quirks/EUR-USD_1h_no_timezone.json"},
	} {
		got := get(t, srv, "/time_series?symbol=EUR/USD&interval="+c.interval+"&outputsize=3")
		if want := readRecorded(t, c.file); !reflect.DeepEqual(got, any(want)) && !reflect.DeepEqual(got["values"], want["values"]) {
			t.Errorf("%s: got %v, want %v", c.interval, got["values"], want["values"])
		}
	}
	utc := values(t, get(t, srv, "/time_series?symbol=EUR/USD&interval=1min&outputsize=1&timezone=UTC"))[0]["datetime"].(string)
	local := values(t, get(t, srv, "/time_series?symbol=EUR/USD&interval=1min&outputsize=1"))[0]["datetime"].(string)
	if d := mustTime(t, local).Sub(mustTime(t, utc)); d != 11*time.Hour {
		t.Errorf("EUR/USD without timezone differs from UTC by %s, want 11h", d)
	}
	// Crypto is quoted in UTC either way.
	a := datetimes(values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=1min&outputsize=2")))
	b := datetimes(values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=1min&outputsize=2&timezone=UTC")))
	if !reflect.DeepEqual(a, b) {
		t.Errorf("BTC/USD moves without timezone: %v vs %v", a, b)
	}
}

func TestShiftMovesIntradayWholeHoursAndLeavesDailyAlone(t *testing.T) {
	sm := loadTestSamples(t)
	rec := sm.RecordingEnd().Add(-20 * time.Hour)
	shift := 36 * time.Hour
	srv, _ := newServer(t, rec, shift)
	row := values(t, get(t, srv, "/time_series?symbol=BTC/USD&interval=1min&timezone=UTC&outputsize=1"))[0]
	got := mustTime(t, row["datetime"].(string))
	if got.Before(rec.Add(shift).Add(-3*time.Minute)) || got.After(rec.Add(shift)) {
		t.Errorf("newest bar %s is not within three minutes before now=%s", got, rec.Add(shift))
	}
	daily := values(t, get(t, srv, "/time_series?symbol=AAPL&interval=1day&timezone=UTC&outputsize=1"))[0]["datetime"]
	if daily != "2026-12-11" {
		t.Errorf("daily series was shifted: %v", daily)
	}
	rsi := values(t, get(t, srv, "/rsi?symbol=EUR/USD&interval=1h&timezone=UTC&outputsize=1"))[0]["datetime"].(string)
	if mustTime(t, rsi).Minute() != 0 {
		t.Errorf("1h indicator row not on the hour: %s", rsi)
	}
}

func TestWindowParameters(t *testing.T) {
	srv, _ := newServer(t, afterRecording(t), 0)
	base := "/time_series?symbol=AAPL&interval=1day&timezone=UTC"
	if n := len(values(t, get(t, srv, base))); n != 30 {
		t.Errorf("default outputsize gave %d rows, want 30", n)
	}
	desc := datetimes(values(t, get(t, srv, base+"&outputsize=3")))
	asc := datetimes(values(t, get(t, srv, base+"&outputsize=3&order=ASC")))
	if len(desc) != 3 || desc[0] != "2026-12-11" || asc[2] != desc[0] || asc[0] != desc[2] {
		t.Errorf("order: desc %v asc %v", desc, asc)
	}
	rng := datetimes(values(t, get(t, srv, base+"&start_date=2026-12-02&end_date=2026-12-08")))
	if !reflect.DeepEqual(rng, []string{"2026-12-08", "2026-12-07", "2026-12-04", "2026-12-03", "2026-12-02"}) {
		t.Errorf("date range: %v", rng)
	}
	if rr := do(srv, http.MethodGet, base+"&outputsize=zero", ""); rr.Code != 400 {
		t.Errorf("bad outputsize: %d", rr.Code)
	}
	// Paging of press releases over the recorded pool.
	page := func(p string) []string {
		doc := get(t, srv, "/press_releases?symbol=AAPL&start_date=2026-11-01T00:00:00&outputsize=2&timezone=UTC&page="+p)
		var ids []string
		for _, r := range doc["press_releases"].([]any) {
			ids = append(ids, r.(map[string]any)["id"].(string))
		}
		return ids
	}
	if p1, p2, p99 := page("1"), page("2"), page("99"); len(p1) != 2 || len(p2) != 2 || len(p99) != 0 || p1[0] == p2[0] {
		t.Errorf("pages: %v %v %v", p1, p2, p99)
	}
}

func TestFaultInjection(t *testing.T) {
	rec := loadTestSamples(t).RecordingEnd().Add(5 * time.Minute)
	srv, _ := newServer(t, rec, 0)
	target := "/time_series?symbol=BTC/USD&interval=1min&timezone=UTC&outputsize=1"

	if rr := do(srv, http.MethodPost, "/_stub/fault", `{"fail_next":2,"fail_status":502}`); rr.Code != 200 {
		t.Fatalf("arm: %d %s", rr.Code, rr.Body)
	}
	for range 2 {
		if rr := do(srv, http.MethodGet, target, ""); rr.Code != 502 {
			t.Errorf("injected failure: %d", rr.Code)
		}
	}
	if rr := do(srv, http.MethodGet, target, ""); rr.Code != 200 {
		t.Errorf("after the failures: %d", rr.Code)
	}

	do(srv, http.MethodPost, "/_stub/fault", `{"error_body_next":1,"error_code":429,"error_message":"slow down"}`)
	rr := do(srv, http.MethodGet, target, "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"error"`) || !strings.Contains(rr.Body.String(), `"code":429`) {
		t.Errorf("error body on 200: %d %s", rr.Code, rr.Body)
	}
	if rr := do(srv, http.MethodGet, target, ""); !strings.Contains(rr.Body.String(), `"status":"ok"`) {
		t.Errorf("error body must fire once: %s", rr.Body)
	}

	before := values(t, get(t, srv, target))[0]["datetime"].(string)
	do(srv, http.MethodPost, "/_stub/fault", `{"hold":{"symbol":"BTC/USD","bars":1}}`)
	held := values(t, get(t, srv, target))[0]["datetime"].(string)
	if want := mustTime(t, before).Add(-time.Minute).Format(dateTimeLayout); held != want {
		t.Errorf("held newest bar %s, want %s", held, want)
	}
	do(srv, http.MethodPost, "/_stub/fault", `{"hold":{"symbol":"BTC/USD","bars":0}}`)
	if again := values(t, get(t, srv, target))[0]["datetime"].(string); again != before {
		t.Errorf("hold not cleared: %s vs %s", again, before)
	}

	do(srv, http.MethodPost, "/_stub/fault", `{"press_release":{"symbol":"AAPL","title":"Injected"}}`)
	doc := get(t, srv, "/press_releases?symbol=AAPL&outputsize=2")
	first := doc["press_releases"].([]any)[0].(map[string]any)
	if first["title"] != "Injected" || first["datetime"] != rec.Format("2006-01-02T15:04:05Z") {
		t.Errorf("injected press release not on top: %v", first)
	}

	for _, body := range []string{`{"fail_status":200,"fail_next":1}`, `{"nope":1}`, `{"hold":{"symbol":"ZZZ","bars":1}}`, `{"press_release":{"symbol":"AAPL"}}`, `nonsense`} {
		if rr := do(srv, http.MethodPost, "/_stub/fault", body); rr.Code != 400 {
			t.Errorf("fault %s: %d, want 400", body, rr.Code)
		}
	}
	do(srv, http.MethodPost, "/_stub/fault", `{"fail_next":5}`)
	do(srv, http.MethodPost, "/_stub/fault", `{"reset":true}`)
	if rr := do(srv, http.MethodGet, target, ""); rr.Code != 200 {
		t.Errorf("reset did not clear the failures: %d", rr.Code)
	}
}

func TestIndicatorParametersMustMatchTheRecording(t *testing.T) {
	srv, _ := newServer(t, afterRecording(t), 0)
	base := "&symbol=AAPL&interval=1day&timezone=UTC&outputsize=1"
	for _, ok := range []string{"/rsi?time_period=14", "/rsi?series_type=CLOSE", "/macd?fast_period=12&slow_period=26&signal_period=9", "/bbands?sd=2&ma_type=SMA", "/bbands?ma_type=EMA"} {
		if rr := do(srv, http.MethodGet, ok+base, ""); rr.Code != 200 {
			t.Errorf("%s: %d %s", ok, rr.Code, rr.Body)
		}
	}
	for _, bad := range []string{"/rsi?time_period=7", "/macd?fast_period=5", "/rsi?series_type=open", "/bbands?sd=3", "/sma?time_period=50"} {
		if rr := do(srv, http.MethodGet, bad+base, ""); rr.Code != 404 || !strings.Contains(rr.Body.String(), "no recording") {
			t.Errorf("%s: %d %s, want the no-recording 404", bad, rr.Code, rr.Body)
		}
	}
}

func TestDailyRowsAfterTheClockAreDropped(t *testing.T) {
	// Recorded clock on 2026-12-08 (a Tuesday): the 08th is the open bar, later days do not exist yet.
	srv, _ := newServer(t, time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC), 48*time.Hour)
	for _, target := range []string{
		"/time_series?symbol=AAPL&interval=1day&timezone=UTC&outputsize=3",
		"/rsi?symbol=AAPL&interval=1day&timezone=UTC&outputsize=3",
	} {
		rows := values(t, get(t, srv, target))
		if got := rows[0]["datetime"]; got != "2026-12-08" || len(rows) != 3 {
			t.Errorf("%s: newest %v with %d rows, want 2026-12-08 as the open bar", target, got, len(rows))
		}
	}
}

func TestMissingIntervalIsAnError(t *testing.T) {
	srv, _ := newServer(t, afterRecording(t), 0)
	rr := do(srv, http.MethodGet, "/time_series?symbol=AAPL&timezone=UTC", "")
	if rr.Code != 400 || !strings.Contains(rr.Body.String(), `"status":"error"`) {
		t.Errorf("%d %s", rr.Code, rr.Body)
	}
}

func TestStatsCountRequestsWithoutUTC(t *testing.T) {
	srv, _ := newServer(t, afterRecording(t), 0)
	count := func() string {
		rr := do(srv, http.MethodGet, "/_stub/stats", "")
		return rr.Body.String()
	}
	do(srv, http.MethodGet, "/time_series?symbol=AAPL&interval=1day&timezone=UTC", "")
	if got := count(); !strings.Contains(got, `":0}`) {
		t.Errorf("after a UTC request: %s", got)
	}
	do(srv, http.MethodGet, "/time_series?symbol=AAPL&interval=1day", "")
	do(srv, http.MethodGet, "/rsi?symbol=AAPL&interval=1day&timezone=Exchange", "")
	if got := count(); !strings.Contains(got, `":2}`) {
		t.Errorf("after two requests without UTC: %s", got)
	}
	do(srv, http.MethodPost, "/_stub/fault", `{"reset":true}`)
	if got := count(); !strings.Contains(got, `":0}`) {
		t.Errorf("after reset: %s", got)
	}
}
