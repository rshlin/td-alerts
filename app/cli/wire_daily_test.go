package cli

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"
	"time"

	"td-alerts/app/marketdata/client"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/platform/secret"
	"td-alerts/app/platform/sqlite"
	"td-alerts/app/server"
	streamservice "td-alerts/app/stream/service"
	"td-alerts/internal/tdstub"
)

// recorded is a moment just after the samples were recorded (12.12, 13:49–13:54 UTC): the public cases'
// windows end on 2026-12-11 for every symbol then.
var recorded = time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)

// stubURL serves the recorded samples, or skips the test when they are absent.
func stubURL(t *testing.T) string {
	t.Helper()
	dir := os.Getenv("TDALERTS_SAMPLES")
	if dir == "" {
		dir = "../../testdata/twelvedata"
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("samples directory %s is absent: %v", dir, err)
	}
	samples, err := tdstub.LoadSamples(dir)
	if err != nil {
		t.Fatal(err)
	}
	stub, err := tdstub.New(tdstub.Config{Samples: samples, Now: func() time.Time { return recorded }, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(stub.Handler())
	t.Cleanup(srv.Close)
	return srv.URL
}

// dailyAPI serves the rules and daily controllers, wired as in production, over a real database and
// router, with Twelve Data at restURL and the clock at recorded.
func dailyAPI(t *testing.T, restURL string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.Config{BaseURL: restURL, APIKey: secret.Secret("test"), Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clock := marketdata.RealClock()
	clock.Now = func() time.Time { return recorded }
	credits := marketdata.DefaultConfig()
	credits.MaxAttempts = 1
	md, err := marketdata.New(credits, c, marketdata.Options{Clock: &clock})
	if err != nil {
		t.Fatal(err)
	}
	w := &wiring{store: liteStorage(db), marketData: md}
	w.cfg.Stream.Config = streamservice.DefaultConfig()
	if w.dailyData, err = marketdata.NewDaily(md, marketdata.DefaultDailyConfig()); err != nil {
		t.Fatal(err)
	}
	for _, wire := range []func(*wiring) error{wireStream, wireRules, wireDaily} {
		if err := wire(w); err != nil {
			t.Fatal(err)
		}
	}
	srv, err := server.New(server.Config{Addr: "127.0.0.1:0", MaxBodyBytes: 1 << 20, ShutdownTimeout: time.Second},
		slog.New(slog.DiscardHandler), w.controllers)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-done //nolint:errcheck // the shutdown result is not under test
		_ = db.Close()
	})
	return "http://" + ln.Addr().String()
}

// createRule creates the rule for u1 and returns its id.
func createRule(t *testing.T, base, body string) string {
	t.Helper()
	status, resp := call(t, http.MethodPost, base+"/users/u1/rules", body)
	var created struct {
		RuleID string `json:"rule_id"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(resp), &created) != nil {
		t.Fatalf("create = %d %s", status, resp)
	}
	return created.RuleID
}

type backtestAlert struct {
	Symbol      string             `json:"symbol"`
	TriggeredAt string             `json:"triggered_at"`
	Values      map[string]float64 `json:"values"`
}

// backtest returns the alerts as "symbol date", in response order.
func backtest(t *testing.T, base, user, id, query string) []string {
	t.Helper()
	status, resp := call(t, http.MethodGet, base+"/users/"+user+"/rules/"+id+"/backtest"+query, "")
	var got struct {
		Alerts []backtestAlert `json:"alerts"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(resp), &got) != nil || got.Alerts == nil {
		t.Fatalf("backtest = %d %s, want 200 with an alerts array", status, resp)
	}
	out := []string{}
	for _, a := range got.Alerts {
		if len(a.Values) == 0 {
			t.Errorf("alert %+v has no values", a)
		}
		out = append(out, a.Symbol+" "+a.TriggeredAt)
	}
	return out
}

func TestBacktestPublicCasesOverHTTP(t *testing.T) {
	base := dailyAPI(t, stubURL(t))
	var cases map[string]json.RawMessage
	b, err := os.ReadFile("../condition/testdata/public_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	type publicCase struct {
		ID       string          `json:"id"`
		Rule     json.RawMessage `json:"rule"`
		Days     int             `json:"days"`
		Expected []struct {
			Symbol string `json:"symbol"`
			Date   string `json:"date"`
		} `json:"expected"`
	}
	var all, fundamentals []publicCase
	if err := json.Unmarshal(cases["daily"], &all); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(cases["fundamentals"], &fundamentals); err != nil {
		t.Fatal(err)
	}
	all = append(all, fundamentals...)
	if len(all) != 16 {
		t.Fatalf("%d cases, want 16", len(all))
	}
	for _, c := range all {
		t.Run(c.ID, func(t *testing.T) {
			got := backtest(t, base, "u1", createRule(t, base, string(c.Rule)), "?days="+strconv.Itoa(c.Days))
			if !sort.SliceIsSorted(got, func(i, j int) bool { return got[i][len(got[i])-10:] < got[j][len(got[j])-10:] }) {
				t.Errorf("alerts %v are not oldest first", got)
			}
			want := []string{}
			for _, e := range c.Expected {
				want = append(want, e.Symbol+" "+e.Date)
			}
			sort.Strings(got)
			sort.Strings(want)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("alerts = %v, want %v", got, want)
			}
		})
	}
}

func TestBacktestOverHTTP(t *testing.T) {
	base := dailyAPI(t, stubURL(t))
	crossing := `{"left":{"price":{}},"op":"crosses_below","right":{"value":700}}`

	t.Run("an ETF has no earnings, so a crossing gated by them never fires", func(t *testing.T) {
		price := createRule(t, base, ruleBody("spy", `["SPY"]`, crossing))
		if got := backtest(t, base, "u1", price, ""); !reflect.DeepEqual(got, []string{"SPY 2026-11-20"}) {
			t.Fatalf("price alone = %v, want the crossing on SPY 2026-11-20", got)
		}
		gated := createRule(t, base, ruleBody("spy earnings", `["SPY"]`,
			`{"all":[{"left":{"field":"earnings.earnings.0.surprise_prc"},"op":"gt","right":{"value":-1000}},`+crossing+`]}`))
		if got := backtest(t, base, "u1", gated, "?days=30"); len(got) != 0 {
			t.Errorf("gated by SPY earnings = %v, want none", got)
		}
	})

	t.Run("the window is the last days candles", func(t *testing.T) {
		id := createRule(t, base, ruleBody("spy", `["SPY"]`, crossing))
		if got := backtest(t, base, "u1", id, "?days=14"); len(got) != 0 {
			t.Errorf("days=14 = %v, want none: 2026-11-20 is the day before the window", got)
		}
	})

	daily := createRule(t, base, ruleBody("rsi", `["AAPL"]`, rsiDaily))
	intraday := createRule(t, base, ruleBody("rsi 5min", `["BTC/USD"]`, `{"left":{"indicator":{"name":"rsi","interval":"5min"}},"op":"lt","right":{"value":30}}`))
	for _, tt := range []struct {
		name, user, id, query string
		status                int
	}{
		{"unknown rule", "u1", "nope", "", http.StatusNotFound},
		{"rule of another user", "u2", daily, "", http.StatusNotFound},
		{"intraday indicator", "u1", intraday, "", http.StatusBadRequest},
		{"days 0", "u1", daily, "?days=0", http.StatusBadRequest},
		{"days 366", "u1", daily, "?days=366", http.StatusBadRequest},
		{"days not a number", "u1", daily, "?days=many", http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, body := call(t, http.MethodGet, base+"/users/"+tt.user+"/rules/"+tt.id+"/backtest"+tt.query, "")
			if status != tt.status {
				t.Errorf("status = %d %s, want %d", status, body, tt.status)
			}
		})
	}
}

func TestBacktestFailedRequestIs503(t *testing.T) {
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(down.Close)
	base := dailyAPI(t, down.URL)
	id := createRule(t, base, ruleBody("rsi", `["AAPL"]`, rsiDaily))
	status, body := call(t, http.MethodGet, base+"/users/u1/rules/"+id+"/backtest", "")
	if status != http.StatusServiceUnavailable {
		t.Errorf("status = %d %s, want 503", status, body)
	}
}
