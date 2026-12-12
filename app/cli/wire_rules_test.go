package cli

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"td-alerts/app/platform/sqlite"
	"td-alerts/app/server"
	streamservice "td-alerts/app/stream/service"
)

// rulesAPI serves only the rules controller, wired as in production, over a real database and router.
func rulesAPI(t *testing.T) string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	w := &wiring{store: liteStorage(db)}
	w.cfg.Stream.Config = streamservice.DefaultConfig()
	if err := wireStream(w); err != nil {
		t.Fatal(err)
	}
	if err := wireRules(w); err != nil {
		t.Fatal(err)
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

func call(t *testing.T, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

const (
	priceRule = `{"left":{"price":{}},"op":"gt","right":{"value":1}}`
	rsiDaily  = `{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"lt","right":{"value":30}}`
)

func ruleBody(name, symbols, cond string) string {
	return `{"name":"` + name + `","symbols":` + symbols + `,"condition":` + cond + `}`
}

func TestRulesCreateListDeleteOverHTTP(t *testing.T) {
	base := rulesAPI(t)
	var ids []string
	for _, name := range []string{"first", "second"} {
		status, body := call(t, http.MethodPost, base+"/users/u1/rules", ruleBody(name, `["EUR/USD","BTC/USD","EUR/USD"]`, priceRule))
		var created struct {
			RuleID string `json:"rule_id"`
		}
		if status != http.StatusCreated || json.Unmarshal([]byte(body), &created) != nil || created.RuleID == "" {
			t.Fatalf("create = %d %s, want 201 with a rule_id", status, body)
		}
		ids = append(ids, created.RuleID)
	}
	if ids[0] == ids[1] {
		t.Fatalf("rule ids are equal: %v", ids)
	}

	list := func(user string) []struct {
		RuleID    string          `json:"rule_id"`
		Name      string          `json:"name"`
		Symbols   []string        `json:"symbols"`
		Condition json.RawMessage `json:"condition"`
	} {
		t.Helper()
		status, body := call(t, http.MethodGet, base+"/users/"+user+"/rules", "")
		var got struct {
			Rules []struct {
				RuleID    string          `json:"rule_id"`
				Name      string          `json:"name"`
				Symbols   []string        `json:"symbols"`
				Condition json.RawMessage `json:"condition"`
			} `json:"rules"`
		}
		if status != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Rules == nil {
			t.Fatalf("list %s = %d %s, want 200 with a rules array", user, status, body)
		}
		return got.Rules
	}
	got := list("u1")
	if len(got) != 2 || got[0].RuleID != ids[0] || got[1].RuleID != ids[1] || got[0].Name != "first" {
		t.Fatalf("list = %+v, want the two rules oldest first", got)
	}
	if strings.Join(got[0].Symbols, ",") != "EUR/USD,BTC/USD" {
		t.Errorf("symbols = %v, want duplicates removed in order", got[0].Symbols)
	}
	if string(got[0].Condition) != priceRule {
		t.Errorf("condition = %s, want %s", got[0].Condition, priceRule)
	}
	if other := list("u2"); len(other) != 0 {
		t.Errorf("another user sees %d rules", len(other))
	}

	if status, body := call(t, http.MethodDelete, base+"/users/u2/rules/"+ids[0], ""); status != http.StatusNotFound {
		t.Errorf("delete of another user's rule = %d %s, want 404", status, body)
	}
	if len(list("u1")) != 2 {
		t.Fatal("another user's delete removed the rule")
	}
	if status, body := call(t, http.MethodDelete, base+"/users/u1/rules/"+ids[0], ""); status != http.StatusNoContent {
		t.Errorf("delete = %d %s, want 204", status, body)
	}
	if status, _ := call(t, http.MethodDelete, base+"/users/u1/rules/"+ids[0], ""); status != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", status)
	}
	if got := list("u1"); len(got) != 1 || got[0].RuleID != ids[1] {
		t.Errorf("after delete list = %+v", got)
	}
}

func TestRulesValidationOverHTTP(t *testing.T) {
	base := rulesAPI(t)
	tests := []struct {
		name, body, want string
	}{
		{"missing right", ruleBody("x", `["A"]`, `{"all":[`+priceRule+`,{"left":{"price":{}},"op":"gt"}]}`), "condition.all[1].right: missing"},
		{"empty symbols", ruleBody("x", `[]`, priceRule), "symbols"},
		{"blank symbol", ruleBody("x", `[""]`, priceRule), "symbols[0]"},
		{"EVAL in daily rule", ruleBody("x", `["AAPL","EVAL:A"]`, rsiDaily), "symbols[1]"},
		{"mixed intraday and daily", ruleBody("x", `["AAPL"]`,
			`{"all":[`+rsiDaily+`,{"left":{"indicator":{"name":"rsi","interval":"5min"}},"op":"lt","right":{"value":30}}]}`), "condition.all[1]"},
		{"intraday non-local indicator", ruleBody("x", `["AAPL"]`,
			`{"left":{"indicator":{"name":"adx","interval":"5min"}},"op":"gt","right":{"value":20}}`), "adx"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body := call(t, http.MethodPost, base+"/users/u1/rules", tt.body)
			if status != http.StatusBadRequest || !strings.Contains(body, tt.want) {
				t.Errorf("create = %d %s, want 400 containing %q", status, body, tt.want)
			}
		})
	}
	if status, body := call(t, http.MethodPost, base+"/users/u1/rules", ruleBody("x", `["EVAL:A"]`, priceRule)); status != http.StatusCreated {
		t.Errorf("EVAL symbol in a stream rule = %d %s, want 201", status, body)
	}
	if status, body := call(t, http.MethodPost, base+"/users/u1/rules", ruleBody("x", `["AAPL"]`, rsiDaily)); status != http.StatusCreated {
		t.Errorf("daily rule = %d %s, want 201", status, body)
	}
}
