package render_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"

	"td-alerts/internal/adapters/render"
	"td-alerts/internal/domain"
)

func TestPayloadIsValidJSON(t *testing.T) {
	const (
		ts   = 1_700_000_000_000_000_001 // does not survive a float64
		recv = 1_700_000_000_500_000_003
	)
	tests := []struct {
		name     string
		rule     domain.Rule
		symbol   string
		tick     domain.Tick
		tickOf   string
		up       bool
		value    float64
		hasValue bool
		want     string
	}{
		{
			name: "last, quoting",
			rule: domain.Rule{
				ID: "r\\1", Owner: "Zoë \"z\"\n\x01 <日本>\xff", Symbol: "*",
				Mode: domain.CrossAny, Level: 1e21,
			},
			symbol: "BRK\"A",
			tick:   domain.Tick{Price: 1e-7, TS: ts, Recv: recv, N: 18446744073709551615},
			up:     true,
			want: `{"rule_id":"r\\1","owner":"Zoë \"z\"\n\u0001 <日本>�","symbol":"BRK\"A",
				"series":{"kind":"last"},"mode":"crosses","level":1000000000000000000000,
				"price":0.0000001,"tick_ts":1700000000000000001,"recv_ns":1700000000500000003,
				"n":18446744073709551615,"dir":"up","fire_no":7}`,
		},
		{
			name: "pct_change",
			rule: domain.Rule{
				ID: "r2", Owner: "u", Mode: domain.CrossDown, Level: -2.5,
				Series: domain.SeriesSpec{Kind: domain.KindPctChange, Base: domain.BaseMin, Window: 60_000_000_000},
			},
			symbol: "EUR/USD", tick: domain.Tick{Price: 1.07, N: 2}, value: -2.75, hasValue: true,
			want: `{"rule_id":"r2","owner":"u","symbol":"EUR/USD",
				"series":{"kind":"pct_change","window_ms":60000,"base":"min"},"mode":"crosses_down","level":-2.5,
				"price":1.07,"tick_ts":0,"recv_ns":0,"n":2,"dir":"down","fire_no":7,"value":-2.75}`,
		},
		{
			name: "sma",
			rule: domain.Rule{
				ID: "r3", Owner: "u", Mode: domain.IsAbove, Level: 10,
				Series: domain.SeriesSpec{Kind: domain.KindSMA, N: 20},
			},
			symbol: "AAPL", tick: domain.Tick{Price: 12, N: 3}, up: true, value: 0, hasValue: true,
			want: `{"rule_id":"r3","owner":"u","symbol":"AAPL",
				"series":{"kind":"sma","n":20},"mode":"is_above","level":10,
				"price":12,"tick_ts":0,"recv_ns":0,"n":3,"dir":"up","fire_no":7,"value":0}`,
		},
		{
			name: "volume_sum",
			rule: domain.Rule{
				ID: "r4", Owner: "u", Mode: domain.IsBelow, Level: 5000,
				Series: domain.SeriesSpec{Kind: domain.KindVolumeSum, Window: 1_000_000_000},
			},
			symbol: "AAPL", tick: domain.Tick{Price: 12, N: 4}, value: 4999, hasValue: true,
			want: `{"rule_id":"r4","owner":"u","symbol":"AAPL",
				"series":{"kind":"volume_sum","window_ms":1000},"mode":"is_below","level":5000,
				"price":12,"tick_ts":0,"recv_ns":0,"n":4,"dir":"down","fire_no":7,"value":4999}`,
		},
		{
			name: "pair fired by the other symbol",
			rule: domain.Rule{
				ID: "r5", Owner: "u", Mode: domain.CrossAny, Level: 2,
				Pair: &domain.PairSpec{Op: domain.Ratio, OtherSymbol: "B\"C", Other: domain.SeriesSpec{Kind: domain.KindEMA, N: 3}},
			},
			symbol: "AAPL", tick: domain.Tick{Price: 50, N: 9}, tickOf: "B\"C", up: true, value: 2.5, hasValue: true,
			want: `{"rule_id":"r5","owner":"u","symbol":"AAPL","series":{"kind":"last"},
				"pair":{"op":"ratio","symbol":"B\"C","series":{"kind":"ema","n":3}},"mode":"crosses","level":2,
				"price":50,"tick_ts":0,"recv_ns":0,"n":9,"tick_symbol":"B\"C","dir":"up","fire_no":7,"value":2.5}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := render.New()
			prefix := r.RulePrefix(nil, &tt.rule, tt.symbol)
			tail := r.TickTail(nil, &tt.tick, tt.tickOf)
			const before = "earlier payload"
			out := r.Firing([]byte(before), prefix, tail, tt.up, 7, tt.value, tt.hasValue)
			payload, found := bytes.CutPrefix(out, []byte(before))
			if !found {
				t.Fatalf("%q does not extend the given buffer", out)
			}
			if bytes.ContainsAny(payload, "\r\n") {
				t.Errorf("a line break in %q would end the SSE data line", payload)
			}
			got, want := decode(t, append(payload, '}')), decode(t, []byte(tt.want))
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got  %v\nwant %v", got, want)
			}
		})
	}
}

// A panic here would be one of a shard. Such rules are refused, but not by the renderer.
func TestRuleWithUnknownConstantsIsRendered(t *testing.T) {
	const none = 200
	series := domain.SeriesSpec{Kind: none}
	rule := domain.Rule{
		Mode: none, Series: domain.SeriesSpec{Kind: domain.KindPctChange, Base: none},
		Pair: &domain.PairSpec{Op: none, Other: series},
	}
	decode(t, append(render.New().RulePrefix(nil, &rule, "A"), '}'))
}

// decode keeps numbers as written, so that no digit can get lost unnoticed.
func decode(t *testing.T, data []byte) map[string]any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v map[string]any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("%v in %s", err, data)
	}
	return v
}
