package worker

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/internal/tdstub"
)

// stubSource knows BTC/USD and EUR/USD with recorded-like series and n stocks without one.
func stubSource(n int) *tdstub.WSSource {
	end := time.Date(2026, 12, 12, 9, 47, 0, 0, time.UTC)
	mk := func(start, step float64, dec int) *tdstub.WSSeries {
		s := &tdstub.WSSeries{Decimals: dec}
		for i := 3000; i >= 0; i-- {
			o := start + step*float64(i%7)
			s.Bars = append(s.Bars, tdstub.WSBar{Time: end.Add(-time.Duration(i) * time.Minute), Open: o, High: o + step*3, Low: o - step, Close: o + step*2})
		}
		return s
	}
	src := &tdstub.WSSource{
		Series: map[string]*tdstub.WSSeries{"BTC/USD": mk(47000, 5, 2), "EUR/USD": mk(1.07, 0.0001, 5)},
		Instruments: []tdstub.WSInstrument{
			{Symbol: "BTC/USD", Exchange: "Binance", Type: "DIGITAL_CURRENCY", CurrencyBase: "Bitcoin", CurrencyQuote: "US Dollar"},
			{Symbol: "EUR/USD", Exchange: "PHYSICAL CURRENCY", Type: "PHYSICAL_CURRENCY", CurrencyBase: "Euro", CurrencyQuote: "US Dollar"},
		},
	}
	for i := range n {
		src.Instruments = append(src.Instruments, tdstub.WSInstrument{Symbol: fmt.Sprintf("S%03d", i), Exchange: "NASDAQ", Type: "COMMON_STOCK"})
	}
	return src
}

func newStub(t *testing.T, stocksN int, cfg tdstub.WSConfig) (*tdstub.WSServer, string) {
	t.Helper()
	cfg.Source = stubSource(stocksN)
	if cfg.TickMin == 0 {
		cfg.TickMin = 30 * time.Millisecond
	}
	srv, err := tdstub.NewWSServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { srv.DropAll() })
	return srv, ts.URL
}

func stubWS(base string) string { return "ws" + strings.TrimPrefix(base, "http") + tdstub.WSPath }

func stubFault(t *testing.T, base, body string) {
	t.Helper()
	resp, err := http.Post(base+tdstub.WSFaultPath, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fault status %d", resp.StatusCode)
	}
}

func stubConfig(url string) Config {
	cfg := fastConfig(url)
	cfg.Silence = 400 * time.Millisecond
	cfg.Heartbeat = 100 * time.Millisecond
	return cfg
}

func TestStubTicksAndMissingKey(t *testing.T) {
	_, base := newStub(t, 0, tdstub.WSConfig{})
	rec := &recorder{}
	c := start(t, stubConfig(stubWS(base)), "k", rec, Deps{})
	c.Want(set("BTC/USD", "EUR/USD", "NOPE/XXX"))
	waitFor(t, "ticks of both symbols", 3*time.Second, func() bool {
		seen := map[string]bool{}
		for _, tk := range rec.all() {
			seen[tk.Symbol] = true
			if tk.Price <= 0 || tk.TS.IsZero() || tk.ReceivedAt.IsZero() {
				t.Errorf("bad tick %+v", tk)
			}
		}
		return seen["BTC/USD"] && seen["EUR/USD"]
	})
	if got := c.Unknown(); !slices.Equal(got, []string{"NOPE/XXX"}) {
		t.Fatalf("unknown = %v", got)
	}
	// A missing key is refused with 401: the client keeps retrying and never connects.
	empty := New(stubConfig(stubWS(base)), "", func(tickT) {}, Deps{})
	if _, err := empty.session(t.Context(), false); err == nil {
		t.Fatal("missing apikey must fail")
	}
}

func TestStubDropAndLateReleaseRecovers(t *testing.T) {
	srv, base := newStub(t, 0, tdstub.WSConfig{KeyLimit: 2, ReleaseDelay: 400 * time.Millisecond})
	rec := &recorder{}
	c := start(t, stubConfig(stubWS(base)), "k", rec, Deps{})
	c.Want(set("BTC/USD", "EUR/USD"))
	waitFor(t, "subscribed", 3*time.Second, func() bool { return len(c.Subscribed()) == 2 })
	before := len(rec.all())
	if n := srv.DropAll(); n != 1 {
		t.Fatalf("dropped %d", n)
	}
	// The stub still charges the old symbols for 400 ms: the new connection first sees
	// the limit text, keeps the symbols wanted and gets them by retry.
	waitFor(t, "resubscribed after the release", 5*time.Second, func() bool { return len(c.Subscribed()) == 2 })
	waitFor(t, "ticks again", 3*time.Second, func() bool { return len(rec.all()) > before+2 })
}

func TestStubSilenceReconnects(t *testing.T) {
	_, base := newStub(t, 0, tdstub.WSConfig{ReleaseDelay: 50 * time.Millisecond})
	m := &fakeMetrics{}
	c := start(t, stubConfig(stubWS(base)), "k", &recorder{}, Deps{Metrics: m})
	c.Want(set("BTC/USD"))
	waitFor(t, "subscribed", 3*time.Second, func() bool { return c.Pending() == 0 })
	stubFault(t, base, `{"silent_seconds":0.8}`)
	waitFor(t, "reconnect after silence", 5*time.Second, func() bool { n, _ := m.get(); return n >= 1 })
	waitFor(t, "subscribed again", 5*time.Second, func() bool { return c.Pending() == 0 })
}

func TestStubLimitPriorityEviction(t *testing.T) {
	_, base := newStub(t, 600, tdstub.WSConfig{})
	cfg := stubConfig(stubWS(base))
	cfg.Silence = 5 * time.Second
	cfg.Heartbeat = time.Second
	priorityScenario(t, cfg)
}
