package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/app"
)

func newService(t *testing.T, change func(*app.Settings)) *Service {
	t.Helper()
	settings, err := app.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.HTTPAddr, settings.RulesDB = "127.0.0.1:0", filepath.Join(t.TempDir(), "rules.db")
	change(&settings)
	s, err := New(settings)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The page shares the root of the API, so it must not take over any of its routes.
func TestPageIsServedBesideTheAPI(t *testing.T) {
	s := newService(t, func(*app.Settings) {})
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- s.Run(ctx) }()
	defer func() {
		stop()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	}()

	call := func(method, path, body string, status int, contentType string) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, "http://"+s.Addr()+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != status || resp.Header.Get("Content-Type") != contentType {
			t.Fatalf("%s %s: %s, %q: %.200s", method, path, resp.Status, resp.Header.Get("Content-Type"), got)
		}
		return string(got)
	}

	if page := call("GET", "/", "", http.StatusOK, "text/html; charset=utf-8"); !strings.HasPrefix(page, "<!DOCTYPE html>") {
		t.Errorf("GET /: %.100q", page)
	}
	call("GET", "/no-such-path", "", http.StatusNotFound, "text/plain; charset=utf-8")
	call("GET", "/stats", "", http.StatusOK, "application/json")

	rule := `{"owner":"demo","symbol":"AAPL","series":{"kind":"last"},"mode":"crosses","level":100,"rearm":"every"}`
	var created struct{ Rules []struct{ ID string } }
	if err := json.Unmarshal([]byte(call("POST", "/rules", rule, http.StatusOK, "application/json")), &created); err != nil {
		t.Fatal(err)
	}
	call("DELETE", "/rules/"+created.Rules[0].ID+"?owner=demo", "", http.StatusOK, "application/json")
}

// onceRead closes read when the first Read has returned everything.
type onceRead struct {
	io.Reader
	io.Writer
	read chan struct{}
}

func (r *onceRead) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		close(r.read)
	}
	return n, err
}

func TestSlowClientDoesNotHoldUpShutdown(t *testing.T) {
	const firings = 100_000 // about 30 MB, more than the log and the socket buffers hold
	var ticks strings.Builder
	for i := range firings + 1 {
		fmt.Fprintf(&ticks, `{"event":"price","symbol":"AAPL","timestamp":%d,"price":%d}`+"\n", 1592249566+i, 99+i%2*2)
	}
	s := newService(t, func(settings *app.Settings) {
		settings.LogBytes = 1 << 20
		settings.ReadBuffer = ticks.Len()      // a single Read, which the engine finishes after the stop
		settings.WriteDeadline = 1 * time.Hour // the client is live although it reads nothing
	})
	s.drainTimeout = 200 * time.Millisecond
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stopped := make(chan error, 1)
	go func() { stopped <- s.Run(ctx) }()

	rule := `{"owner":"u1","symbol":"AAPL","series":{"kind":"last"},"mode":"crosses","level":100,"rearm":"every"}`
	created, err := http.Post("http://"+s.Addr()+"/rules", "application/json", strings.NewReader(rule))
	if err != nil {
		t.Fatal(err)
	}
	_ = created.Body.Close()
	stream, err := http.Get("http://" + s.Addr() + "/alerts/stream?owner=u1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Body.Close() }()

	feed := &onceRead{strings.NewReader(ticks.String()), io.Discard, make(chan struct{})}
	go func() { _ = s.Engine.Ingest(context.Background(), feed, framing.NDJSON()) }()
	<-feed.read
	stop()
	select {
	case err := <-stopped:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("still waiting for the client")
	}
	stats := s.Engine.Stats()
	if j := stats.Journal; stats.Firings != firings || j.Dropped == 0 || j.Head+j.Dropped != firings {
		t.Errorf("%d firings, %d stored, %d counted as dropped, want %d in all", stats.Firings, j.Head, j.Dropped, firings)
	}
}
