package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/daily/domain"
	"td-alerts/app/daily/service"
	"td-alerts/app/indicator"
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/platform/apperr"
	rulesdomain "td-alerts/app/rules/domain"
)

type fakeRules map[string]rulesdomain.Rule // by user + "/" + rule id

func (f fakeRules) Get(_ context.Context, userID, ruleID string) (rulesdomain.Rule, error) {
	r, ok := f[userID+"/"+ruleID]
	if !ok {
		return rulesdomain.Rule{}, apperr.Errorf(apperr.NotFound, "rule %q not found", ruleID)
	}
	return r, nil
}

type call struct {
	symbol string
	keys   []condition.OperandKey
	days   int
	prio   mddomain.Priority
}

// fakeSource serves price frames from closes per symbol, a day apart, or fails a symbol.
type fakeSource struct {
	closes map[string][]float64
	fail   map[string]error
	calls  []call
}

var day0 = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

func (f *fakeSource) Load(context.Context, string, []condition.OperandKey, time.Time) (condition.Frame, error) {
	return nil, errors.New("not used by the backtest")
}

func (f *fakeSource) Frames(_ context.Context, symbol string, keys []condition.OperandKey, days int, prio mddomain.Priority) ([]marketdata.DailyFrame, error) {
	f.calls = append(f.calls, call{symbol, keys, days, prio})
	if err := f.fail[symbol]; err != nil {
		return nil, err
	}
	var out []marketdata.DailyFrame
	for i, c := range f.closes[symbol] {
		out = append(out, marketdata.DailyFrame{Date: day0.AddDate(0, 0, i), Frame: condition.Frame{"price": condition.Of(c)}})
	}
	return out[max(0, len(out)-days):], nil
}

func newBacktester(t *testing.T, src *fakeSource, conds map[string]string) *service.Backtester {
	t.Helper()
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	rs := fakeRules{}
	for id, cond := range conds {
		rs["u1/"+id] = rulesdomain.Rule{ID: id, UserID: "u1", Symbols: []string{"AAPL", "EVAL:A", "MSFT"}, Condition: json.RawMessage(cond)}
	}
	return service.NewBacktester(rs, src, condition.NewParser(cat))
}

func TestBacktestAcrossSymbols(t *testing.T) {
	src := &fakeSource{closes: map[string][]float64{
		"AAPL": {5, 11, 9, 12, 13},
		"MSFT": {5, 5, 11, 9, 9},
	}}
	b := newBacktester(t, src, map[string]string{
		"r1": `{"any":[{"left":{"price":{}},"op":"gt","right":{"value":10}},{"news":{}}]}`,
	})
	got, err := b.Backtest(context.Background(), "u1", "r1", 3)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, a := range got {
		seen = append(seen, a.Symbol+" "+a.Date.Format(time.DateOnly))
	}
	// AAPL's window is days 2..4 (state from day 1: active), MSFT's too (state from day 1: false).
	want := []string{"MSFT 2026-11-04", "AAPL 2026-11-05"}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("alerts = %v, want %v (oldest first)", seen, want)
	}
	if len(src.calls) != 2 {
		t.Fatalf("calls = %+v, want AAPL and MSFT only (EVAL: has no daily candles)", src.calls)
	}
	for _, c := range src.calls {
		if c.days != 5 || c.prio != mddomain.Backtest || !reflect.DeepEqual(c.keys, []condition.OperandKey{"price"}) {
			t.Errorf("call %+v, want days+2 = 5 at backtest priority, keys [price] without news", c)
		}
	}
}

func TestBacktestErrors(t *testing.T) {
	src := &fakeSource{closes: map[string][]float64{"AAPL": {1}, "MSFT": {1}}}
	b := newBacktester(t, src, map[string]string{
		"price":    `{"left":{"price":{}},"op":"gt","right":{"value":10}}`,
		"intraday": `{"left":{"indicator":{"name":"rsi","interval":"5min"}},"op":"lt","right":{"value":30}}`,
	})
	tests := []struct {
		name, user, rule string
		days             int
		kind             apperr.Kind
	}{
		{"unknown rule", "u1", "nope", 30, apperr.NotFound},
		{"rule of another user", "u2", "price", 30, apperr.NotFound},
		{"intraday indicator", "u1", "intraday", 30, apperr.Invalid},
		{"days 0", "u1", "price", 0, apperr.Invalid},
		{"days 366", "u1", "price", domain.MaxDays + 1, apperr.Invalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			alerts, err := b.Backtest(context.Background(), tt.user, tt.rule, tt.days)
			if kind, _ := apperr.KindOf(err); kind != tt.kind || alerts != nil {
				t.Errorf("Backtest = %v, %v (kind %q); want no alerts and kind %q", alerts, err, kind, tt.kind)
			}
		})
	}
}

// TestBacktestMarketDataErrors: a market data error keeps its cause and kind; only a failed request
// is Unavailable (503), and a cancelled context stays a cancellation.
func TestBacktestMarketDataErrors(t *testing.T) {
	malformed := errors.New("daily answer: bad datetime")
	tests := []struct {
		name string
		err  error
		kind apperr.Kind // "" = no kind (500)
	}{
		{"failed request", &mddomain.Error{Reason: mddomain.ReasonUnavailable, Status: 502}, apperr.Unavailable},
		{"rate limited", mddomain.ErrRateLimited, apperr.Unavailable},
		{"rejected request", mddomain.ErrInvalid, apperr.Invalid},
		{"malformed answer", malformed, ""},
		{"cancelled", context.Canceled, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeSource{closes: map[string][]float64{"AAPL": {1}}, fail: map[string]error{"MSFT": tt.err}}
			b := newBacktester(t, src, map[string]string{"price": `{"left":{"price":{}},"op":"gt","right":{"value":10}}`})
			alerts, err := b.Backtest(context.Background(), "u1", "price", 30)
			kind, _ := apperr.KindOf(err)
			if alerts != nil || !errors.Is(err, tt.err) || kind != tt.kind {
				t.Errorf("Backtest = %v, %v (kind %q); want no alerts, the cause kept and kind %q", alerts, err, kind, tt.kind)
			}
		})
	}
}
