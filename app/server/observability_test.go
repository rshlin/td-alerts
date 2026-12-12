package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"td-alerts/app/platform/metrics"
	"td-alerts/app/platform/sqlite"
)

// jsonLogger returns a logger that writes JSON lines into the returned buffer.
func jsonLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewJSONHandler(&buf, nil)), &buf
}

func get(t *testing.T, h http.Handler, target string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRequestIDIsKeptOrGenerated(t *testing.T) {
	h := newTestRouter(t, stubs())
	if got := get(t, h, "/healthz", "X-Request-ID", "abc-123").Header().Get("X-Request-ID"); got != "abc-123" {
		t.Errorf("given id = %q, want it echoed", got)
	}
	for name, bad := range map[string]string{
		"too long":    strings.Repeat("a", 129),
		"control":     "a\x01b",
		"non-ascii":   "café",
		"empty value": "",
	} {
		got := get(t, h, "/healthz", "X-Request-ID", bad).Header().Get("X-Request-ID")
		if len(got) != 32 || got == bad {
			t.Errorf("%s: id = %q, want a generated 32-char id", name, got)
		}
	}
	if got := get(t, h, "/healthz", "X-Request-ID", strings.Repeat("a", 128)).Header().Get("X-Request-ID"); len(got) != 128 {
		t.Errorf("128-char id was replaced by %q", got)
	}
	a := get(t, h, "/healthz").Header().Get("X-Request-ID")
	b := get(t, h, "/healthz").Header().Get("X-Request-ID")
	if a == "" || a == b {
		t.Errorf("generated ids %q and %q must be set and differ", a, b)
	}
}

func TestEveryLogLineOfARequestCarriesItsID(t *testing.T) {
	logger, buf := jsonLogger()
	r, err := newRouter(testConfig, slog.New(WithRequestID(logger.Handler())), probe{stubs()})
	if err != nil {
		t.Fatal(err)
	}
	// The panic logs from the recovery, the unknown error from the handler mapping; each request
	// also gets its access log line.
	for id, rule := range map[string]string{"rid-1": "panic", "rid-2": "other"} {
		req := httptest.NewRequest(http.MethodDelete, "/users/u/rules/"+rule, nil)
		req.Header.Set("X-Request-ID", id)
		r.ServeHTTP(httptest.NewRecorder(), req)
	}

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) < 4 { // panic, access, failure, access
		t.Fatalf("got %d log lines, want at least 4:\n%s", len(lines), buf)
	}
	seen := map[string]int{}
	for _, line := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %s", line)
		}
		id, _ := rec["request_id"].(string)
		if id != "rid-1" && id != "rid-2" {
			t.Errorf("log line without its request id: %s", line)
		}
		seen[id]++
	}
	if seen["rid-1"] < 2 || seen["rid-2"] < 2 {
		t.Errorf("lines per request id = %v, want at least 2 each", seen)
	}
}

func TestWithRequestIDWrapsOnce(t *testing.T) {
	logger, buf := jsonLogger()
	h := WithRequestID(WithRequestID(logger.Handler()))
	ctx := context.WithValue(context.Background(), requestIDKey{}, "x")
	slog.New(h).InfoContext(ctx, "hi")
	if n := strings.Count(buf.String(), "request_id"); n != 1 {
		t.Errorf("request_id appears %d times in %s", n, buf)
	}
}

func TestTrailingSlashIsAJSON404(t *testing.T) {
	h := newTestRouter(t, stubs())
	for _, target := range []string{"/users/u/rules/", "/healthz/", "/HEALTHZ"} {
		rec := get(t, h, target)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404 (location %q)", target, rec.Code, rec.Header().Get("Location"))
		}
		errorMessage(t, rec.Body.Bytes())
	}
}

func TestReadyzFollowsTheChecks(t *testing.T) {
	ready := &Readiness{}
	var failDB, failFeed error
	ready.Register(Check{Name: "sqlite", Func: func(context.Context) error { return failDB }})
	ready.Register(Check{Name: "feed", Func: func(context.Context) error { return failFeed }})
	c := stubs()
	c.Health = Health{Readiness: ready}
	h := newTestRouter(t, c)

	if rec := get(t, h, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("all checks pass: %d %s", rec.Code, rec.Body)
	}
	failDB, failFeed = errors.New("disk gone"), errors.New("no ticks")
	rec := get(t, h, "/readyz")
	msg := errorMessage(t, rec.Body.Bytes())
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(msg, "sqlite") || !strings.Contains(msg, "feed") {
		t.Errorf("both failing: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "disk gone") || strings.Contains(rec.Body.String(), "no ticks") {
		t.Errorf("503 body leaks the check error: %s", rec.Body)
	}
	failDB = nil
	rec = get(t, h, "/readyz")
	msg = errorMessage(t, rec.Body.Bytes())
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(msg, "sqlite") || !strings.Contains(msg, "feed") {
		t.Errorf("only feed failing: %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, h, "/healthz"); rec.Code != http.StatusOK {
		t.Errorf("/healthz must stay 200 while not ready: %d", rec.Code)
	}
}

func TestReadyzWithAClosedDatabase(t *testing.T) {
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	ready := &Readiness{}
	ready.Register(Check{Name: "sqlite", Func: func(ctx context.Context) error {
		return errors.Join(db.Write.PingContext(ctx), db.Read.PingContext(ctx))
	}})
	c := stubs()
	c.Health = Health{Readiness: ready}
	h := newTestRouter(t, c)

	if rec := get(t, h, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("open database: %d %s", rec.Code, rec.Body)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	rec := get(t, h, "/readyz")
	if msg := errorMessage(t, rec.Body.Bytes()); rec.Code != http.StatusServiceUnavailable || !strings.Contains(msg, "sqlite") {
		t.Errorf("closed database: %d %s", rec.Code, rec.Body)
	}
}

func TestReadyzDefaultsToReady(t *testing.T) {
	if rec := get(t, newTestRouter(t, stubs()), "/readyz"); rec.Code != http.StatusOK {
		t.Errorf("no checks: %d %s", rec.Code, rec.Body)
	}
}

func TestMetricsEndpointListsEveryMetric(t *testing.T) {
	m := metrics.New()
	m.CreditsSpent(1)
	m.CreditsLeft(2)
	m.AlertLatency(time.Millisecond)
	m.TickApplied()
	m.TickDropped("out_of_order")
	m.Reconnected()
	m.DataAge(time.Second)
	m.PendingSymbols(1)

	r, err := newRouter(testConfig, slog.New(slog.DiscardHandler), stubs(), WithMetrics(m.Handler()))
	if err != nil {
		t.Fatal(err)
	}
	rec := get(t, r, "/metrics")
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics = %d", rec.Code)
	}
	for _, name := range []string{
		"tdalerts_api_credits_total", "tdalerts_api_credits_left", "tdalerts_alert_latency_seconds",
		"tdalerts_ticks_total", "tdalerts_ticks_dropped_total", "tdalerts_feed_reconnects_total",
		"tdalerts_feed_data_age_seconds", "tdalerts_feed_pending_symbols",
	} {
		if !strings.Contains(rec.Body.String(), "\n"+name) && !strings.HasPrefix(rec.Body.String(), name) {
			t.Errorf("/metrics lacks %s", name)
		}
	}
	if rec := get(t, newTestRouter(t, stubs()), "/metrics"); rec.Code != http.StatusNotFound {
		t.Errorf("without WithMetrics /metrics = %d, want 404", rec.Code)
	}
}

func TestServeClosesConnectionsWhenShutdownTimesOut(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	r, err := newRouter(testConfig, slog.New(slog.DiscardHandler), stubs())
	if err != nil {
		t.Fatal(err)
	}
	r.GET("/slow", func(c *gin.Context) {
		close(started)
		<-release
	})
	srv := &Server{
		cfg:    Config{ShutdownTimeout: 50 * time.Millisecond},
		logger: slog.New(slog.DiscardHandler),
		http:   &http.Server{Handler: r},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String() + "/slow")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Serve = %v, want the shutdown deadline error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the shutdown timeout")
	}
	close(release)
}
