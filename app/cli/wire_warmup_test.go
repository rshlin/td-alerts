package cli

import (
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/internal/tdstub"
)

// TestLiveIndicatorRuleWarmsUpThroughTheWiring: with the market data and the
// warm-up wired, an indicator rule on a live pair warms up from the stub's
// /time_series and fires once its pair is warm.
func TestLiveIndicatorRuleWarmsUpThroughTheWiring(t *testing.T) {
	sm := samples(t)
	dir := os.Getenv("TDALERTS_SAMPLES")
	if dir == "" {
		dir = "../../testdata/twelvedata"
	}
	src, err := tdstub.LoadWSSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The recording's clock from 09:30:58, when 09:29 is published.
	started := time.Now()
	now := func() time.Time { return time.Date(2026, 12, 12, 9, 30, 58, 0, time.UTC).Add(time.Since(started)) }
	rest, err := tdstub.New(tdstub.Config{Samples: sm, Now: now, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := tdstub.NewWSServer(tdstub.WSConfig{Source: src, Now: now, TickMin: 40 * time.Millisecond, TickMax: 80 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(tdstub.Mount(rest, ws))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { ws.DropAll() })

	url := "ws" + strings.TrimPrefix(srv.URL, "http") + tdstub.WSPath
	w, _ := liveWiring(t, url, filepath.Join(t.TempDir(), "db"), func(w *wiring) error {
		w.cfg.MarketData.Client.BaseURL = srv.URL
		w.cfg.MarketData.Client.Timeout = 5 * time.Second
		w.cfg.MarketData.Credits = marketdata.DefaultConfig()
		w.cfg.MarketData.Daily = marketdata.DefaultDailyConfig()
		return nil
	}, wireMarketData, wireWarmUp)
	id := createLiveRule(t, w, "btc rsi", []string{"BTC/USD"},
		`{"left":{"indicator":{"name":"rsi","interval":"1min","time_period":14}},"op":"gt","right":{"value":0}}`)
	eventually(t, "the alert after the warm-up", 10*time.Second, func() bool {
		return count(t, w.store.read, `SELECT count(*) FROM alerts WHERE rule_id = ?`, id) == 1
	})
	if pairs := w.engine.Warming(); len(pairs) != 0 {
		t.Fatalf("still warming: %+v", pairs)
	}
}
