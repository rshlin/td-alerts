package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"td-alerts/internal/adapters/rulestore"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

// fakeEngine acknowledges in reverse order: the port does not promise one.
type fakeEngine struct {
	live   []*domain.Rule
	fail   error
	before func(rules []*domain.Rule) // called before the rules go live; nil = nothing
}

func (e *fakeEngine) Ready(context.Context) error { return nil }

func (e *fakeEngine) CreateRules(_ context.Context, rules []*domain.Rule) ([]domain.RuleAck, error) {
	if e.before != nil {
		e.before(rules)
	}
	if e.fail != nil {
		return nil, e.fail
	}
	e.live = append(e.live, rules...)
	var acks []domain.RuleAck
	for i := len(rules) - 1; i >= 0; i-- {
		ack := domain.RuleAck{RuleID: rules[i].ID, N: 7, HasBaseline: true, Baseline: rules[i].Level + 1}
		if rules[i].Pair != nil {
			ack.OtherN = 4
		}
		if rules[i].Symbol == "*" {
			ack = domain.RuleAck{RuleID: rules[i].ID, SymbolN: map[string]uint64{"MSFT": 3}}
		}
		acks = append(acks, ack)
	}
	return acks, nil
}

func (e *fakeEngine) DeleteRule(_ context.Context, owner, id string) (domain.RuleAck, error) {
	for i, r := range e.live {
		if r.Owner == owner && r.ID == id {
			e.live = append(e.live[:i], e.live[i+1:]...)
			if r.Symbol == "*" {
				return domain.RuleAck{RuleID: id, SymbolN: map[string]uint64{"AAPL": 2, "MSFT": 5}}, nil
			}
			return domain.RuleAck{RuleID: id, N: 9}, nil
		}
	}
	return domain.RuleAck{}, ports.ErrRuleNotFound
}

func openStore(t *testing.T) *rulestore.Store {
	t.Helper()
	store, err := rulestore.Open(filepath.Join(t.TempDir(), "rules.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func ruleServer(t *testing.T) (url string, e *fakeEngine) {
	t.Helper()
	e = &fakeEngine{}
	return serve(t, Deps{Rules: e, Store: openStore(t), Limits: domain.Limits{
		TSResolution: 1_000_000_000, MaxSeriesN: 100, MaxWindow: 3_600_000_000_000,
	}}), e
}

func call(t *testing.T, method, url, body string) (status int, reply string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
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

// listed returns GET /rules without the IDs, which are returned separately.
func listed(t *testing.T, url, owner string) (rules []map[string]any, ids []string) {
	t.Helper()
	status, body := call(t, http.MethodGet, url+"/rules?owner="+owner, "")
	var reply struct{ Rules []map[string]any }
	if err := json.Unmarshal([]byte(body), &reply); err != nil || status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	for _, r := range reply.Rules {
		ids = append(ids, r["id"].(string))
		delete(r, "id")
	}
	return reply.Rules, ids
}

func TestRuleLifecycle(t *testing.T) {
	url, engine := ruleServer(t)
	const body = `[
		{"owner":"u1","symbol":"AAPL","series":{"kind":"last"},"mode":"crosses","level":100,"rearm":"once"},
		{"owner":"u1","symbol":"*","series":{"kind":"pct_change","window_ms":60000,"base":"max"},"mode":"crosses_up","level":0,"rearm":"every"},
		{"owner":"u1","symbol":"X","series":{"kind":"sma","n":20},"mode":"crosses_down","level":1.5,"rearm":"cooldown","cooldown_ms":1500},
		{"owner":"u1","symbol":"X","series":{"kind":"ema","n":5},"mode":"is_above","level":-1,"rearm":"once"},
		{"owner":"u1","symbol":"X","series":{"kind":"volume_sum","window_ms":1000},"mode":"is_below","level":9,"rearm":"once"},
		{"owner":"u1","symbol":"X","series":{"kind":"last"},"pair":{"op":"ratio","symbol":"MSFT","series":{"kind":"sma","n":3}},
			"all":[{"series":{"kind":"volume_sum","window_ms":1000},"mode":"above","level":500},{"series":{"kind":"last"},"mode":"below","level":0}],
			"mode":"crosses","level":2,"rearm":"once"}]`
	status, reply := call(t, http.MethodPost, url+"/rules", strings.NewReplacer("AAPL", "aapl", "MSFT", "msft").Replace(body))
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, reply)
	}

	ids := make([]string, 0, len(engine.live))
	got := make([]domain.Rule, 0, len(engine.live))
	for _, r := range engine.live {
		ids = append(ids, r.ID)
		rule := *r
		rule.ID = ""
		got = append(got, rule)
	}
	const second = 1_000_000_000
	want := []domain.Rule{
		{Owner: "u1", Symbol: "AAPL", Level: 100},
		{
			Owner: "u1", Symbol: "*", Mode: domain.CrossUp, Rearm: domain.Every,
			Series: domain.SeriesSpec{Kind: domain.KindPctChange, Base: domain.BaseMax, Window: 60 * second},
		},
		{
			Owner: "u1", Symbol: "X", Mode: domain.CrossDown, Level: 1.5, Rearm: domain.Cooldown, Cooldown: 1.5 * second,
			Series: domain.SeriesSpec{Kind: domain.KindSMA, N: 20},
		},
		{Owner: "u1", Symbol: "X", Mode: domain.IsAbove, Level: -1, Series: domain.SeriesSpec{Kind: domain.KindEMA, N: 5}},
		{Owner: "u1", Symbol: "X", Mode: domain.IsBelow, Level: 9, Series: domain.SeriesSpec{Kind: domain.KindVolumeSum, Window: second}},
		{Owner: "u1", Symbol: "X", Level: 2, Pair: &domain.PairSpec{
			Op: domain.Ratio, OtherSymbol: "MSFT", Other: domain.SeriesSpec{Kind: domain.KindSMA, N: 3},
		}, All: []domain.Condition{
			{Series: domain.SeriesSpec{Kind: domain.KindVolumeSum, Window: second}, Above: true, Level: 500}, {},
		}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("engine got %+v\nwant %+v", got, want)
	}

	wantReply := `{"rules":[{"id":"` + ids[0] + `","baseline":101,"n":7},{"id":"` + ids[1] + `","baseline":null,"n":0,"symbols":1}`
	wantEnd := `{"id":"` + ids[5] + `","baseline":3,"n":7,"other_n":4}]}` + "\n"
	if !strings.HasPrefix(reply, wantReply) || !strings.HasSuffix(reply, wantEnd) {
		t.Fatalf("got %s\nwant %s...%s", reply, wantReply, wantEnd)
	}

	var sent []map[string]any
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	rules, listedIDs := listed(t, url, "u1")
	if !reflect.DeepEqual(rules, sent) || !reflect.DeepEqual(listedIDs, ids) {
		t.Fatalf("listed %v %v\nwant %v %v", listedIDs, rules, ids, sent)
	}

	for _, step := range []struct {
		owner         string
		status, rules int
		reply         string
	}{
		{"u2", http.StatusNotFound, 6, `{"error":"rule not found"}`},
		{"u1", http.StatusOK, 5, `{"rules":[{"id":"` + ids[0] + `","baseline":null,"n":9}]}`},
		{"u1", http.StatusNotFound, 5, `{"error":"rule not found"}`},
	} {
		status, reply := call(t, http.MethodDelete, url+"/rules/"+ids[0]+"?owner="+step.owner, "")
		rules, _ := listed(t, url, "")
		if status != step.status || reply != step.reply+"\n" || len(rules) != step.rules || len(engine.live) != step.rules {
			t.Fatalf("%+v: got %d %s, %d rules stored, %d live", step, status, reply, len(rules), len(engine.live))
		}
	}
}

// A feed can have a million symbols, so an ack names them only to those who ask.
func TestWildcardAckNamesTheSymbolsOnRequest(t *testing.T) {
	const rule = `{"owner":"u1","symbol":"*","series":{"kind":"last"},"mode":"crosses","level":1,"rearm":"once"}`
	for _, tt := range []struct{ query, created, deleted string }{
		{"", `"symbols":1}]}`, `"symbols":2}]}`},
		{"&symbol_n=1", `"symbols":1,"symbol_n":{"MSFT":3}}]}`, `"symbols":2,"symbol_n":{"AAPL":2,"MSFT":5}}]}`},
	} {
		url, engine := ruleServer(t)
		if _, reply := call(t, http.MethodPost, url+"/rules?"+tt.query, rule); !strings.HasSuffix(reply, `"n":0,`+tt.created+"\n") {
			t.Errorf("POST with %q: %s", tt.query, reply)
		}
		_, reply := call(t, http.MethodDelete, url+"/rules/"+engine.live[0].ID+"?owner=u1"+tt.query, "")
		if !strings.HasSuffix(reply, `"n":0,`+tt.deleted+"\n") {
			t.Errorf("DELETE with %q: %s", tt.query, reply)
		}
	}
}

func TestInvalidRuleInArrayCreatesNothing(t *testing.T) {
	url, engine := ruleServer(t)
	const (
		valid = `{"owner":"u1","symbol":"A","series":{"kind":"last"},"mode":"crosses","level":1,"rearm":"once"}`
		sma   = `{"owner":"u1","symbol":"A","series":{"kind":"sma","n":3},"mode":"crosses","level":1,"rearm":"once"}`
		pair  = `{"owner":"u1","symbol":"A","series":{"kind":"last"},"pair":{"op":"diff","symbol":"B","series":{"kind":"sma","n":3}},"mode":"crosses","level":1,"rearm":"once"}`
		all   = `{"owner":"u1","symbol":"A","series":{"kind":"last"},"all":[{"series":{"kind":"sma","n":3},"mode":"above","level":5}],"mode":"crosses","level":1,"rearm":"once"}`
		pct   = `{"owner":"u1","symbol":"A","series":{"kind":"pct_change","window_ms":1000,"base":"min"},"mode":"crosses","level":1,"rearm":"once"}`
	)
	for _, c := range []struct{ rule, old, broken, field string }{
		{valid, `"owner":"u1"`, `"owner":""`, "owner"},
		{valid, `"kind":"last"`, `"kind":"median"`, "series.kind"},
		{valid, `"kind":"last"`, `"kind":"last","n":1`, "series.n"},
		{sma, `"n":3`, `"n":3,"window_ms":1000`, "series.window_ms"},
		{sma, `"n":3`, `"n":3,"base":"min"`, "series.base"},
		{sma, `"n":3`, `"n":3000000000`, "series.n"},
		{sma, `"n":3`, `"n":0`, "series.n"},
		{sma, `"n":3`, `"n":101`, "series.n: must be at most 100 (MAX_SERIES_N)"},
		{pct, `"window_ms":1000`, `"window_ms":3600001`, "series.window_ms: must be at most 1h0m0s (MAX_WINDOW)"},
		{pct, `"base":"min"`, `"base":"median"`, "series.base"},
		{pct, `"window_ms":1000`, `"window_ms":999`, "series.window_ms"},
		{pct, `"window_ms":1000`, `"window_ms":9223372036855`, "series.window_ms"}, // overflows int64 ns
		{valid, `"crosses"`, `"above"`, "mode"},
		{valid, `"level":1,`, ``, "level"},
		{valid, `"once"`, `"never"`, "rearm"},
		{valid, `"once"`, `"cooldown"`, "cooldown_ms"},
		{valid, `"once"`, `"once","cooldown_ms":1000`, "cooldown_ms"},
		{valid, `"level"`, `"price"`, "price"},
		{pair, `"diff"`, `"sum"`, "pair.op"},
		{pair, `"symbol":"B"`, `"symbol":""`, "pair.symbol"},
		{pair, `"symbol":"B"`, `"symbol":"*"`, "pair.symbol"},
		{pair, `"symbol":"A"`, `"symbol":"*"`, "a pair needs one symbol"},
		{pair, `"n":3`, `"n":0`, "pair.series.n"},
		{pair, `"kind":"sma","n":3`, `"kind":"volume_sum","window_ms":999`, "pair.series.window_ms"},
		{pair, `"n":3}`, `"n":3},"pair":{}`, "a pair of a pair"},
		{all, `"mode":"above"`, `"mode":"crosses"`, "all[0].mode"},
		{all, `,"level":5`, ``, "all[0].level"},
		{all, `"n":3`, `"n":0`, "all[0].series.n"},
		{all, `"kind":"sma","n":3`, `"kind":"volume_sum","window_ms":999`, "all[0].series.window_ms"},
		{all, `"all":[`, `"all":[` + strings.Repeat(`{"series":{"kind":"last"},"mode":"below","level":1},`, 8), "all: more than 8"},
	} {
		broken := strings.Replace(c.rule, c.old, c.broken, 1)
		status, reply := call(t, http.MethodPost, url+"/rules", "["+valid+","+broken+","+valid+"]")
		if status != http.StatusBadRequest || !strings.Contains(reply, "rule 1: ") || !strings.Contains(reply, c.field) {
			t.Errorf("%s: %d %s", broken, status, reply)
		}
	}
	for _, body := range []string{"", "[]", "[" + valid, valid + valid, "[" + strings.Repeat(valid+",", 100_000) + valid + "]"} {
		if status, reply := call(t, http.MethodPost, url+"/rules", body); status != http.StatusBadRequest {
			t.Errorf("%d bytes: %d %s", len(body), status, reply)
		}
	}
	if status, reply := call(t, http.MethodPost, url+"/rules", valid+strings.Repeat(" ", maxRulesBody)); status != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized body: %d %s", status, reply)
	}
	if rules, _ := listed(t, url, ""); len(rules) != 0 || len(engine.live) != 0 {
		t.Fatalf("%d rules stored, %d live", len(rules), len(engine.live))
	}
}
