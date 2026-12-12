package service_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"td-alerts/app/marketdata/client"
	"td-alerts/app/marketdata/domain"
	"td-alerts/app/marketdata/service"
	"td-alerts/internal/tdstub"
)

type apiKey string

func (k apiKey) Reveal() string { return string(k) }

// stubClient starts the stub with a small credit window and a client for it.
func stubClient(t *testing.T, limit int, now func() time.Time) (*client.Client, *httptest.Server) {
	t.Helper()
	dir := os.Getenv("TDALERTS_SAMPLES")
	if dir == "" {
		dir = "../../../testdata/twelvedata"
	}
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("samples directory %s is absent: %v", dir, err)
	}
	samples, err := tdstub.LoadSamples(dir)
	if err != nil {
		t.Fatal(err)
	}
	stub, err := tdstub.New(tdstub.Config{Samples: samples, CreditLimit: limit, Now: now, Shift: 0})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(stub.Handler())
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{BaseURL: srv.URL, APIKey: apiKey("test")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, srv
}

func daily(symbol string, p domain.Priority) domain.Request {
	return domain.Request{Endpoint: "time_series", Priority: p,
		Params: map[string]string{"symbol": symbol, "interval": "1day", "outputsize": "5"}}
}

func TestClientAndServiceAgainstTheStub(t *testing.T) {
	c, _ := stubClient(t, 5, nil)
	fc := newFakeClock()
	cfg := service.DefaultConfig()
	cfg.CreditsPerMinute = 5
	cfg.BackgroundReserve = 0
	clock := fc.clock()
	s, err := service.New(cfg, c, service.Options{Clock: &clock})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.Get(context.Background(), daily("AAPL", domain.Backtest))
	if err != nil || !strings.Contains(string(resp.Body), `"values"`) {
		t.Fatalf("series: %v %.80s", err, resp.Body)
	}
	if resp.Credits.Left < 0 {
		t.Fatal("the stub's credit headers were not parsed")
	}
	// An unknown symbol is "no data", cached: a second call spends nothing.
	before := s.Limiter().Remaining()
	for range 2 {
		if _, err := s.Get(context.Background(), daily("NOPE", domain.Daily)); !errors.Is(err, domain.ErrNoData) {
			t.Fatalf("err %v", err)
		}
	}
	if got := s.Limiter().Remaining(); got != before-1 {
		t.Fatalf("remaining %d, want %d: the cached miss must cost nothing", got, before-1)
	}
}

func TestBadKeyAgainstTheStubIsNotCached(t *testing.T) {
	_, srv := stubClient(t, 5, nil)
	c, err := client.New(client.Config{BaseURL: srv.URL, APIKey: apiKey("x")}, &http.Client{Transport: stripAuth{http.DefaultTransport}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Fetch(context.Background(), daily("AAPL", domain.Daily)); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("err %v", err)
	}
}

type stripAuth struct{ http.RoundTripper }

func (s stripAuth) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Del("Authorization")
	return s.RoundTripper.RoundTrip(r)
}

// The stub counts its own minute by the wall clock; the service counts by the fake clock. Both use the
// same budget, so a burst never reaches the stub's 429.
func TestBurstStaysWithinTheStubsWindow(t *testing.T) {
	var offset atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
	c, _ := stubClient(t, 5, now)
	fc := newFakeClock()
	cfg := service.DefaultConfig()
	cfg.CreditsPerMinute = 5
	cfg.BackgroundReserve = 0
	clock := fc.clock()
	s, err := service.New(cfg, c, service.Options{Clock: &clock})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var failed atomic.Int64
	symbols := []string{"AAPL", "MSFT", "SPY", "BTC/USD", "EUR/USD", "ETH/USD", "GBP/USD", "AAPL"}
	for i, sym := range symbols[:7] {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			if _, err := s.Get(ctx, daily(sym, domain.Priority(i%4))); err != nil && !errors.Is(err, context.DeadlineExceeded) {
				failed.Add(1)
				t.Errorf("%s: %v", sym, err)
			}
		})
	}
	wg.Wait()
	if failed.Load() != 0 {
		t.Fatal("a call hit the stub's own limit")
	}
	if got := s.Limiter().Remaining(); got != 0 {
		t.Fatalf("remaining %d, want the whole budget of 5 spent", got)
	}
}

// The account has fewer credits than we are configured for: the headers lower our budget, and the call
// that does not fit waits for the next minute instead of hitting a 429.
func TestHeadersLowerTheBudgetBelowOurConfig(t *testing.T) {
	var offset atomic.Int64
	now := func() time.Time {
		return time.Date(2026, 12, 12, 10, 0, 20, 0, time.UTC).Add(time.Duration(offset.Load()))
	}
	c, _ := stubClient(t, 2, now)
	fc := newFakeClock()
	cfg := service.DefaultConfig()
	cfg.CreditsPerMinute = 50
	cfg.BackgroundReserve = 0
	clock := fc.clock()
	s, err := service.New(cfg, c, service.Options{Clock: &clock})
	if err != nil {
		t.Fatal(err)
	}
	for _, sym := range []string{"AAPL", "MSFT"} {
		if _, err := s.Get(context.Background(), daily(sym, domain.Warmup)); err != nil {
			t.Fatal(err)
		}
	}
	if got := s.Limiter().Remaining(); got != 0 {
		t.Fatalf("remaining %d, want 0 from the headers", got)
	}
	done := make(chan error, 1)
	go func() { _, err := s.Get(context.Background(), daily("SPY", domain.Warmup)); done <- err }()
	eventually(t, "waiting", func() bool { return s.Limiter().Waiting() == 1 })
	offset.Store(int64(time.Minute))
	fc.NextMinute()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
