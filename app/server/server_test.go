package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	alerts "td-alerts/app/alerts/controller"
	alertsdomain "td-alerts/app/alerts/domain"
	"td-alerts/app/alerts/service"
	"td-alerts/app/api"
	daily "td-alerts/app/daily/controller"
	"td-alerts/app/platform/apperr"
	rules "td-alerts/app/rules/controller"
	stream "td-alerts/app/stream/controller"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

var testConfig = Config{Addr: "127.0.0.1:0", MaxBodyBytes: 1024, ShutdownTimeout: time.Second, ForwardTimeout: time.Second}

// noAlerts lists nothing; it parses since like the real service does for an empty store.
type noAlerts struct{}

func (noAlerts) List(_ context.Context, _, since string) ([]alertsdomain.Alert, error) {
	if since == "yesterday" {
		return nil, apperr.New(apperr.Invalid, "since: not a time")
	}
	return nil, nil
}

func stubs() Controllers {
	return Controllers{
		RulesController:  rules.New(nil),
		AlertsController: alerts.New(noAlerts{}),
		DailyController:  daily.New(nil),
		StreamController: stream.New(nil, nil),
	}
}

// probe overrides some operations to expose what the server does with their input and output.
type probe struct{ Controllers }

// ListRules echoes the decoded user_id as a rule id.
func (probe) ListRules(_ context.Context, req api.ListRulesRequestObject) (api.ListRulesResponseObject, error) {
	return api.ListRules200JSONResponse{Rules: []api.Rule{{RuleId: req.UserId}}}, nil
}

// DeleteRule fails with the kind named by rule_id.
func (probe) DeleteRule(_ context.Context, req api.DeleteRuleRequestObject) (api.DeleteRuleResponseObject, error) {
	switch req.RuleId {
	case "invalid":
		return nil, fmt.Errorf("delete: %w", apperr.New(apperr.Invalid, "rule_id: bad"))
	case "missing":
		return nil, apperr.New(apperr.NotFound, "rule missing not found")
	case "unavailable":
		return nil, apperr.Errorf(apperr.Unavailable, "storage: %w", errors.New("disk busy"))
	case "panic":
		panic("boom")
	default:
		return nil, errors.New("secret internal detail")
	}
}

func newTestRouter(t *testing.T, ssi api.StrictServerInterface) http.Handler {
	t.Helper()
	r, err := newRouter(testConfig, slog.New(slog.DiscardHandler), ssi)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func do(t *testing.T, h http.Handler, method, target, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// errorMessage requires the body to be exactly {"error": "<non-empty>"} and returns the message.
func errorMessage(t *testing.T, body []byte) string {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, body)
	}
	msg, ok := got["error"].(string)
	if len(got) != 1 || !ok || msg == "" {
		t.Fatalf(`body is not {"error": "..."}: %s`, body)
	}
	return msg
}

func TestOpenAPIJSONServesTheEmbeddedSpec(t *testing.T) {
	status, body := do(t, newTestRouter(t, stubs()), http.MethodGet, "/openapi.json", "")
	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	var got struct {
		OpenAPI string         `json:"openapi"`
		Paths   map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	spec, err := api.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	if got.OpenAPI != spec.OpenAPI {
		t.Errorf("openapi = %q, want %q", got.OpenAPI, spec.OpenAPI)
	}
	for path := range spec.Paths.Map() {
		if _, ok := got.Paths[path]; !ok {
			t.Errorf("path %s missing from /openapi.json", path)
		}
	}
	if len(got.Paths) != spec.Paths.Len() {
		t.Errorf("/openapi.json has %d paths, spec has %d", len(got.Paths), spec.Paths.Len())
	}
}

func TestErrorsAreJSON(t *testing.T) {
	h := newTestRouter(t, probe{stubs()})
	tests := []struct {
		name, method, target, body string
		status                     int
		contains                   string
	}{
		{"unknown route", http.MethodGet, "/nope", "", http.StatusNotFound, "no route"},
		{"wrong method", http.MethodPut, "/users/u1/rules", "", http.StatusMethodNotAllowed, "not allowed"},
		{"broken JSON", http.MethodPost, "/users/u1/rules", `{"name": `, http.StatusBadRequest, "not valid JSON"},
		{"empty body", http.MethodPost, "/users/u1/rules", ``, http.StatusBadRequest, "not valid JSON"},
		{"data after the object", http.MethodPost, "/users/u1/rules", `{"name": "a"} x`, http.StatusBadRequest, "after top-level value"},
		{"JSON syntax", http.MethodPost, "/eval/ticks", `{"ticks": [}`, http.StatusBadRequest, "at byte"},
		{"wrong JSON type", http.MethodPost, "/users/u1/rules", `{"symbols": "AAPL"}`, http.StatusBadRequest, "symbols: must be an array"},
		{"body too large", http.MethodPost, "/users/u1/rules", `{"name": "` + strings.Repeat("x", 2000) + `"}`, http.StatusRequestEntityTooLarge, "larger than 1024 bytes"},
		{"bad query parameter", http.MethodGet, "/users/u1/rules/r1/backtest?days=abc", "", http.StatusBadRequest, "days"},
		{"bad since", http.MethodGet, "/users/u1/alerts?since=yesterday", "", http.StatusBadRequest, "since"},
		{"kind invalid", http.MethodDelete, "/users/u1/rules/invalid", "", http.StatusBadRequest, "delete: rule_id: bad"},
		{"kind not found", http.MethodDelete, "/users/u1/rules/missing", "", http.StatusNotFound, "rule missing not found"},
		{"kind unavailable", http.MethodDelete, "/users/u1/rules/unavailable", "", http.StatusServiceUnavailable, "storage: disk busy"},
		{"no kind", http.MethodDelete, "/users/u1/rules/other", "", http.StatusInternalServerError, "internal error"},
		{"panic", http.MethodDelete, "/users/u1/rules/panic", "", http.StatusInternalServerError, "internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := do(t, h, tt.method, tt.target, tt.body)
			if status != tt.status {
				t.Errorf("status = %d, want %d (body %s)", status, tt.status, body)
			}
			if msg := errorMessage(t, body); !strings.Contains(msg, tt.contains) {
				t.Errorf("error = %q, want it to contain %q", msg, tt.contains)
			}
		})
	}
}

func TestUserIDIsDecodedOnce(t *testing.T) {
	h := newTestRouter(t, probe{stubs()})
	tests := []struct{ raw, want string }{
		{"plain", "plain"},
		{"a%2Fb+c", "a/b+c"},
		{"a+b", "a+b"},
		{"a%20b", "a b"},
		{"a%252F", "a%2F"},
	}
	for _, tt := range tests {
		t.Run(tt.raw, func(t *testing.T) {
			status, body := do(t, h, http.MethodGet, "/users/"+tt.raw+"/rules", "")
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", status, body)
			}
			var got api.RuleList
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if len(got.Rules) != 1 || got.Rules[0].RuleId != tt.want {
				t.Errorf("handler got user_id %s, want %q", body, tt.want)
			}
		})
	}
}

func TestHealthzIsOK(t *testing.T) {
	h := newTestRouter(t, stubs())
	status, body := do(t, h, http.MethodGet, "/healthz", "")
	if status != http.StatusOK || !strings.Contains(string(body), `"ok"`) {
		t.Errorf("/healthz = %d %s, want 200 ok", status, body)
	}
}

func TestServeShutsDownGracefully(t *testing.T) {
	srv, err := New(testConfig, slog.New(slog.DiscardHandler), stubs())
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve after cancel = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
}

func TestAlertsAreServed(t *testing.T) {
	h := newTestRouter(t, stubs())
	status, body := do(t, h, http.MethodGet, "/users/u1/alerts?since=2026-12-12T15:00:00Z", "")
	if status != http.StatusOK || strings.TrimSpace(string(body)) != `{"alerts":[]}` {
		t.Errorf("= %d %s, want 200 with an empty list", status, body)
	}
}

func TestAlertsBadSinceIs400(t *testing.T) {
	h := newTestRouter(t, Controllers{AlertsController: alerts.New(service.New(emptyStore{}))})
	status, body := do(t, h, http.MethodGet, "/users/u1/alerts?since=yesterday", "")
	if msg := errorMessage(t, body); status != http.StatusBadRequest || !strings.HasPrefix(msg, "since:") {
		t.Errorf("= %d %s, want 400 with a since reason", status, body)
	}
}

type emptyStore struct{}

func (emptyStore) List(context.Context, string, time.Time) ([]alertsdomain.Alert, error) {
	return nil, nil
}

// ctxProbe records the context its operation was given.
type ctxProbe struct {
	Controllers
	got context.Context
}

func (p *ctxProbe) ListRules(ctx context.Context, _ api.ListRulesRequestObject) (api.ListRulesResponseObject, error) {
	p.got = ctx
	return api.ListRules200JSONResponse{}, nil
}

func TestHandlerContextIsTheRequestContext(t *testing.T) {
	p := &ctxProbe{Controllers: stubs()}
	h := newTestRouter(t, p)
	req := httptest.NewRequest(http.MethodGet, "/users/u1/rules", nil)
	req.Header.Set(requestIDHeader, "abc-123")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if p.got == nil {
		t.Fatal("handler not called")
	}
	if _, ok := p.got.(*gin.Context); ok {
		t.Fatal("handler received the pooled *gin.Context")
	}
	if id := RequestID(p.got); id != "abc-123" {
		t.Errorf("request id = %q, want abc-123", id)
	}
}

// CreateRule echoes the decoded name as the new rule id.
func (probe) CreateRule(_ context.Context, req api.CreateRuleRequestObject) (api.CreateRuleResponseObject, error) {
	return api.CreateRule201JSONResponse{RuleId: *req.Body.Name}, nil
}

func TestCreateRuleRejectsUnknownTopLevelKey(t *testing.T) {
	h := newTestRouter(t, probe{stubs()})
	const cond = `"condition": {"left": {"price": {}}, "op": "typo"}`
	status, body := do(t, h, http.MethodPost, "/users/u1/rules", `{"nmae": "x", "symbols": ["A"], `+cond+`}`)
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", status, body)
	}
	if msg := errorMessage(t, body); msg != `unknown field "nmae"` {
		t.Errorf("error = %q", msg)
	}
	// Keys inside the condition are the domain parser's business, not this check's.
	status, body = do(t, h, http.MethodPost, "/users/u1/rules", `{"name": "r1", "symbols": ["A"], `+cond+`}`)
	if status != http.StatusCreated || !strings.Contains(string(body), `"r1"`) {
		t.Errorf("valid body: status = %d, body %s, want 201 with r1", status, body)
	}
}
