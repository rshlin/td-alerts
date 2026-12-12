package client_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/app/marketdata/client"
	"td-alerts/app/marketdata/domain"
	"td-alerts/app/platform/apperr"
)

type seen struct {
	mu    sync.Mutex
	paths []string
	query []map[string]string
	auth  []string
}

func newServer(t *testing.T, handler http.HandlerFunc) (*client.Client, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := map[string]string{}
		for k, v := range r.URL.Query() {
			q[k] = v[0]
		}
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.query = append(s.query, q)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := client.New(client.Config{BaseURL: srv.URL + "/", APIKey: "k3y", Timeout: time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c, s
}

func TestTimezoneUTCOnSeriesIndicatorAndNews(t *testing.T) {
	c, s := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"status":"ok"}`)) })
	for _, endpoint := range []string{"time_series", "/time_series", "sma", "rsi", "macd", "bbands", "adx", "press_releases"} {
		// The caller's own timezone is overridden.
		req := domain.Request{Endpoint: endpoint, Params: map[string]string{"symbol": "AAPL", "timezone": "Exchange"}}
		if _, err := c.Fetch(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", endpoint, err)
		}
	}
	for i, q := range s.query {
		if q["timezone"] != "UTC" || q["symbol"] != "AAPL" {
			t.Errorf("%s: query %v", s.paths[i], q)
		}
	}
	// Fundamentals take no timezone.
	if _, err := c.Fetch(context.Background(), domain.Request{Endpoint: "earnings", Params: map[string]string{"symbol": "AAPL"}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.query[len(s.query)-1]["timezone"]; ok {
		t.Error("earnings got a timezone")
	}
}

func TestAuthorizationHeaderNotQuery(t *testing.T) {
	c, s := newServer(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	if _, err := c.Fetch(context.Background(), domain.Request{Endpoint: "price"}); err != nil {
		t.Fatal(err)
	}
	if s.auth[0] != "apikey k3y" {
		t.Fatalf("Authorization %q", s.auth[0])
	}
	if _, ok := s.query[0]["apikey"]; ok {
		t.Fatal("the key is in the query")
	}
	if s.paths[0] != "/price" {
		t.Fatalf("path %q", s.paths[0])
	}
}

func TestCreditHeadersAreParsed(t *testing.T) {
	c, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("api-credits-used", "7")
		w.Header().Set("api-credits-left", "603")
		_, _ = w.Write([]byte(`{"a":1}`))
	})
	resp, err := c.Fetch(context.Background(), domain.Request{Endpoint: "price"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Credits != (domain.Credits{Used: 7, Left: 603}) || string(resp.Body) != `{"a":1}` {
		t.Fatalf("%+v %s", resp.Credits, resp.Body)
	}
}

func TestFailureReasons(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   *domain.Error
		credit bool
	}{
		{"error body on 200", 200, `{"code":400,"message":"bad **interval**","status":"error"}`, domain.ErrInvalid, false},
		{"error body 404 on 200", 200, `{"code":404,"message":"symbol","status":"error"}`, domain.ErrNoData, false},
		{"error body 429 on 200", 200, `{"code":429,"message":"out of credits","status":"error"}`, domain.ErrRateLimited, false},
		{"401", 401, `{"code":401,"message":"apikey","status":"error"}`, domain.ErrUnauthorized, false},
		{"403 plan", 403, `{"code":403,"message":"upgrade","status":"error"}`, domain.ErrNoData, false},
		{"404", 404, `{"code":404,"message":"symbol","status":"error"}`, domain.ErrNoData, false},
		{"404 plain text", 404, `404 page not found`, domain.ErrNoData, false},
		{"400", 400, `{"code":400,"message":"p","status":"error"}`, domain.ErrInvalid, false},
		{"429 with headers", 429, `{"code":429,"message":"wait","status":"error"}`, domain.ErrRateLimited, true},
		{"500", 500, `oops`, domain.ErrUnavailable, false},
		{"503 body", 503, `{"code":503,"status":"error"}`, domain.ErrUnavailable, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
				if tt.credit {
					w.Header().Set("api-credits-used", "610")
					w.Header().Set("api-credits-left", "0")
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			_, err := c.Fetch(context.Background(), domain.Request{Endpoint: "time_series"})
			if !errors.Is(err, tt.want) {
				t.Fatalf("err %v, want kind %v", err, tt.want.Reason)
			}
			var de *domain.Error
			errors.As(err, &de)
			if tt.credit && de.Credits != (domain.Credits{Used: 610, Left: 0}) {
				t.Fatalf("credits %+v", de.Credits)
			}
			if !tt.credit && de.Credits != domain.NoCredits {
				t.Fatalf("credits %+v", de.Credits)
			}
		})
	}
}

func TestNetworkErrorIsUnavailableAndHidesTheURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c, err := client.New(client.Config{BaseURL: url, APIKey: "k3y", Timeout: time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Fetch(context.Background(), domain.Request{Endpoint: "price", Params: map[string]string{"symbol": "SECRETSYM"}})
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "SECRETSYM") {
		t.Fatalf("the URL leaked into %q", err)
	}
}

func TestConfigValidateReportsEveryProblem(t *testing.T) {
	err := client.Config{BaseURL: "api", APIKey: " ", Timeout: time.Second}.Validate()
	if err == nil || !strings.Contains(err.Error(), "REST_URL") || !strings.Contains(err.Error(), "API_KEY") {
		t.Fatalf("err %v", err)
	}
	if err := (client.Config{BaseURL: "http://x", APIKey: "k", Timeout: time.Second}).Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestFailuresMapToApperrKinds(t *testing.T) {
	for status, want := range map[int]apperr.Kind{404: apperr.NotFound, 400: apperr.Invalid, 401: apperr.Unavailable, 429: apperr.Unavailable, 503: apperr.Unavailable} {
		c, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		_, err := c.Fetch(context.Background(), domain.Request{Endpoint: "price"})
		if !errors.Is(err, want) {
			t.Errorf("status %d: %v is not %v", status, err, want)
		}
	}
}

func TestOversizedBodyIsAnError(t *testing.T) {
	c, _ := newServer(t, func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1<<20)
		for range 33 {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	if _, err := c.Fetch(context.Background(), domain.Request{Endpoint: "price"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
}
