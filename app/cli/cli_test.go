package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/platform/postgres/pgtest"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	pgtest.Main(m)
}

// noFeed is a feed URL nothing listens on, so serve tests never dial Twelve Data.
const noFeed = "ws://127.0.0.1:9/v1/quotes/price"

// withKey adds the one required variable.
func withKey(environ map[string]string) map[string]string {
	environ["TWELVEDATA_API_KEY"] = "test-key"
	return environ
}

func TestMarketDataConfig(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	md := cfg.MarketData
	if md.Client.BaseURL != "https://api.twelvedata.com" || md.Credits.CreditsPerMinute != 610 || md.Credits.BackgroundReserve != 0.1 {
		t.Errorf("defaults: %q %d %v", md.Client.BaseURL, md.Credits.CreditsPerMinute, md.Credits.BackgroundReserve)
	}
	if md.Daily != marketdata.DefaultDailyConfig() {
		t.Errorf("daily defaults: %+v", md.Daily)
	}
	if fmt.Sprint(md.Client.APIKey) != "***" || md.Client.APIKey.Reveal() != "test-key" {
		t.Errorf("key prints %v", md.Client.APIKey)
	}
	cfg, err = loadConfig(withKey(map[string]string{"TWELVEDATA_CREDITS_PER_MINUTE": "8", "TWELVEDATA_BACKGROUND_RESERVE": "0.25", "TWELVEDATA_REST_URL": "http://127.0.0.1:9",
		"TWELVEDATA_DAILY_SHORT_CACHE": "30s", "TWELVEDATA_FUNDAMENTALS_TTL": "1h"}))
	if err != nil {
		t.Fatal(err)
	}
	if d := cfg.MarketData.Daily; d.ShortCache != 30*time.Second || d.FundamentalsTTL != time.Hour || d.ShortRetries != 3 {
		t.Errorf("daily overrides: %+v", d)
	}
	if cfg.MarketData.Credits.CreditsPerMinute != 8 || cfg.MarketData.Credits.Reserve() != 2 || cfg.MarketData.Client.BaseURL != "http://127.0.0.1:9" {
		t.Errorf("overrides: %+v", cfg.MarketData)
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.Addr != "127.0.0.1:10000" {
		t.Errorf("HTTP.Addr = %q, want 127.0.0.1:10000", cfg.HTTP.Addr)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("LogLevel = %v, want INFO", cfg.LogLevel)
	}
	if cfg.Feed.URL != "wss://ws.twelvedata.com/v1/quotes/price" || cfg.Feed.MaxSymbols != 500 {
		t.Errorf("Feed = %+v, want the documented defaults", cfg.Feed.Config)
	}
}

func TestLoadConfigReadsEnvironment(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{"HTTP_ADDR": "0.0.0.0:8080", "LOG_LEVEL": "debug",
		"TWELVEDATA_WS_URL": "ws://127.0.0.1:9/v1/quotes/price", "TWELVEDATA_WS_RECONCILE": "2s"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTP.Addr != "0.0.0.0:8080" || cfg.LogLevel != slog.LevelDebug {
		t.Errorf("got addr %q level %v", cfg.HTTP.Addr, cfg.LogLevel)
	}
	if cfg.Feed.URL != "ws://127.0.0.1:9/v1/quotes/price" || cfg.Feed.ReconcileEvery != 2*time.Second {
		t.Errorf("got feed URL %q reconcile %v", cfg.Feed.URL, cfg.Feed.ReconcileEvery)
	}
}

func TestLoadConfigReportsEveryError(t *testing.T) {
	tests := []struct {
		name    string
		environ map[string]string
		want    []string
	}{
		{"parse", map[string]string{"LOG_LEVEL": "loud", "HTTP_SHUTDOWN_TIMEOUT": "soon"}, []string{`"loud"`, `"soon"`}},
		{"missing key", map[string]string{}, []string{"TWELVEDATA_API_KEY"}},
		{"marketdata", withKey(map[string]string{"TWELVEDATA_REST_URL": "api", "TWELVEDATA_CREDITS_PER_MINUTE": "0", "TWELVEDATA_BACKGROUND_RESERVE": "2"}),
			[]string{"TWELVEDATA_REST_URL", "CREDITS_PER_MINUTE", "BACKGROUND_RESERVE"}},
		{"daily cache", withKey(map[string]string{"TWELVEDATA_DAILY_RECHECK": "0s", "TWELVEDATA_FUNDAMENTALS_TTL": "-1h"}),
			[]string{"TWELVEDATA_DAILY_RECHECK", "TWELVEDATA_FUNDAMENTALS_TTL"}},
		{"feed", withKey(map[string]string{"TWELVEDATA_WS_URL": "http://x", "TWELVEDATA_WS_MAX_SYMBOLS": "0"}),
			[]string{"TWELVEDATA_WS_URL", "TWELVEDATA_WS_MAX_SYMBOLS"}},
		{"validate", withKey(map[string]string{"HTTP_MAX_BODY_BYTES": "0", "HTTP_SHUTDOWN_TIMEOUT": "0s"}), []string{"HTTP_MAX_BODY_BYTES", "HTTP_SHUTDOWN_TIMEOUT"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(tt.environ)
			if err == nil {
				t.Fatal("loadConfig() = nil error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %s", err, want)
				}
			}
		})
	}
}

func TestServeStopsWhenContextIsDone(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(withKey(map[string]string{"HTTP_ADDR": addr, "DB_PATH": filepath.Join(t.TempDir(), "db"), "TWELVEDATA_WS_URL": noFeed}))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, cfg, slog.New(slog.DiscardHandler)) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not come up: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve() = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve() did not return after cancel")
	}
}

func TestServeFailsWhenAddressIsTaken(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	cfg, err := loadConfig(withKey(map[string]string{"HTTP_ADDR": ln.Addr().String(), "DB_PATH": filepath.Join(t.TempDir(), "db"), "TWELVEDATA_WS_URL": noFeed}))
	if err != nil {
		t.Fatal(err)
	}
	if err := serve(context.Background(), cfg, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("serve() on a taken address = nil error")
	}
}

func TestRunAllLogsAWorkerThatStopsEarly(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	err := runAll(context.Background(), logger, []worker{
		{name: "quitter", run: func(context.Context) error { return nil }},
		{name: "waiter", run: func(ctx context.Context) error { <-ctx.Done(); return nil }},
	})
	if err != nil {
		t.Fatalf("runAll = %v", err)
	}
	var rec map[string]any
	line := strings.TrimSpace(buf.String())
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("want exactly one JSON log line, got %q", line)
	}
	if rec["msg"] != "worker stopped" || rec["level"] != "ERROR" || rec["worker"] != "quitter" {
		t.Errorf("log = %s", line)
	}
}

func TestRunAllStaysQuietOnShutdown(t *testing.T) {
	var buf bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runAll(ctx, slog.New(slog.NewJSONHandler(&buf, nil)), []worker{
		{name: "w", run: func(ctx context.Context) error { <-ctx.Done(); return nil }},
	})
	if err != nil || buf.Len() != 0 {
		t.Errorf("err = %v, log = %q, want neither", err, buf.String())
	}
}
