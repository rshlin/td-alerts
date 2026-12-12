package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"td-alerts/internal/app"
)

// The page shares the root of the API, so it must not take over any of its routes.
func TestPageIsServedBesideTheAPI(t *testing.T) {
	settings, err := app.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.HTTPAddr, settings.RulesDB = "127.0.0.1:0", filepath.Join(t.TempDir(), "rules.db")
	s, err := New(settings)
	if err != nil {
		t.Fatal(err)
	}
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
