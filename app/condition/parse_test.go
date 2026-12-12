package condition_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"td-alerts/app/condition"
)

func TestParseErrorsNamePathAndFix(t *testing.T) {
	p := newParser(t)
	const cmp = `{"left":{"price":{}},"op":"gt","right":{"value":1}}`
	cases := []struct{ in, want string }{
		{`{"all":[` + cmp + `,{"left":{"price":{}},"op":"gt"}]}`, `condition.all[1].right: missing`},
		{`{"any":[{"left":{"indicator":{"name":"rsi","interval":"13min"}},"op":"lt","right":{"value":30}}]}`,
			`condition.any[0].left.indicator.interval: "13min" is not supported; use 1min, 5min, 1h or 1day`},
		{``, `condition: missing`},
		{`null`, `condition: missing`},
		{`[1]`, `condition: must be an object, got array`},
		{`{}`, `condition: empty; use all, any, news or a comparison (left, op, right)`},
		{`{"when":1}`, `condition: unknown key "when"; allowed: all, any, news, left, op, right`},
		{`{"all":[` + cmp + `],"left":{"price":{}}}`,
			`condition: mixes "all" and a comparison (left, op, right); a condition is one of all, any, news or a comparison (left, op, right), so wrap them in all or any`},
		{`{"all":[]}`, `condition.all: must not be empty; give at least one condition`},
		{`{"any":{}}`, `condition.any: must be an array of conditions, got object`},
		{`{"all":[{"any":[` + cmp + `,{"op":"gt","right":{"value":1}}]}]}`, `condition.all[0].any[1].left: missing`},
		{`{"left":{"price":{}},"right":{"value":1}}`,
			`condition.op: missing; use gt, gte, lt, lte, crosses_above or crosses_below`},
		{`{"left":{"price":{}},"op":5,"right":{"value":1}}`, `condition.op: must be a string, got number`},
		{`{"left":{"price":{},"value":1},"op":"gt","right":{"value":1}}`,
			`condition.left: has both "price" and "value"; an operand is exactly one of value, price, indicator, field`},
		{`{"left":{},"op":"gt","right":{"value":1}}`, `condition.left: empty; use one of value, price, indicator, field`},
		{`{"left":{"price":{}},"op":"gt","right":{"value":"1"}}`, `condition.right.value: must be a number, got string`},
		{`{"left":{"price":{"x":1}},"op":"gt","right":{"value":1}}`,
			`condition.left.price: unknown key "x"; it takes no keys, use {}`},
		{`{"left":{"indicator":{"interval":"1day"}},"op":"gt","right":{"value":1}}`, `condition.left.indicator.name: missing`},
		{`{"left":{"indicator":{"name":"rsi"}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.interval: missing; use 1min, 5min, 1h or 1day`},
		{`{"left":{"indicator":{"name":"adx","interval":"5min"}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.name: "adx" is not supported on 5min; on 1min, 5min and 1h use bbands, ema, macd, roc, rsi or sma, or use 1day for adx`},
		{`{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":0}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.time_period: 0 is out of range; use a value of at least 1`},
		{`{"left":{"indicator":{"name":"bbands","interval":"1day","sd":0}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.sd: 0 is out of range; use a value from 0.001 to 50`},
		{`{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":14.5}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.time_period: 14.5 is not a whole number`},
		{`{"left":{"indicator":{"name":"rsi","interval":"1day","period":14}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator: unknown key "period"; rsi takes name, interval, output, series_type, time_period`},
		{`{"left":{"indicator":{"name":"rsi","interval":"1day","series_type":"median"}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.series_type: "median" is not supported; use open, high, low or close`},
		{`{"left":{"indicator":{"name":"macd","interval":"1day","output":"signal"}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.output: "signal" is not an output of macd; use macd, macd_hist or macd_signal`},
		{`{"left":{"indicator":{"name":"bbands","interval":"1day","output":"mid"}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.output: "mid" is not an output of bbands; use lower_band, middle_band or upper_band`},
		{`{"left":{"indicator":{"name":"bbands","interval":"5min","ma_type":"ema"}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.ma_type: "EMA" is only supported in daily rules (interval 1day); on 5min bbands needs ma_type SMA`},
		{`{"left":{"indicator":{"name":"dpo","interval":"1day","centered":true}},"op":"gt","right":{"value":1}}`,
			`condition.left.indicator.centered: must be "true" or "false"`},
		{`{"left":{"field":"earnings"},"op":"gt","right":{"value":1}}`,
			`condition.left.field: "earnings" is not a path; use the endpoint, then the path in its response separated by dots, for example earnings.earnings.0.surprise_prc`},
		{`{"news":{"max_age_hours":-2}}`, `condition.news.max_age_hours: -2 is negative; use 0 or more hours`},
		{`{"news":{"max_age_hours":721}}`, `condition.news.max_age_hours: 721 is more than 720; use at most 720 hours (30 days)`},
		{`{"news":{"since":1}}`, `condition.news: unknown key "since"; allowed: max_age_hours`},
		{`{"all":[{"left":{"field":"earnings.earnings.0.surprise_prc"},"op":"lt","right":{"value":5}},` +
			`{"left":{"indicator":{"name":"rsi","interval":"5min"}},"op":"lt","right":{"value":30}}]}`,
			`condition.all[1].left.indicator.interval: "5min" indicator is a stream operand, but the field at condition.all[0].left.field makes the rule daily; a rule is either stream (1min, 5min, 1h, price) or daily (1day, field, news), so use 1day here or split the rule`},
		{`{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"ema","interval":"1h"}}}]}`,
			`condition.any[1].right.indicator.interval: "1h" indicator is a stream operand, but the news at condition.any[0].news makes the rule daily; a rule is either stream (1min, 5min, 1h, price) or daily (1day, field, news), so use 1day here or split the rule`},
	}
	for _, c := range cases {
		_, err := p.Parse(json.RawMessage(c.in))
		if err == nil || err.Error() != c.want {
			t.Errorf("Parse(%s)\n got %v\nwant %s", c.in, err, c.want)
		}
	}
}

func TestUnknownIndicatorListsValidNames(t *testing.T) {
	_, err := newParser(t).Parse(json.RawMessage(`{"left":{"indicator":{"name":"vibes","interval":"1day"}},"op":"gt","right":{"value":1}}`))
	if err == nil {
		t.Fatal("accepted")
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, `condition.left.indicator.name: "vibes" is not a known indicator; use one of `) ||
		!strings.Contains(msg, "adx, ") || !strings.Contains(msg, "rsi, ") || strings.Contains(msg, " sin,") {
		t.Errorf("err = %s", msg)
	}
}

func TestClassAndOperands(t *testing.T) {
	p := newParser(t)
	cases := []struct {
		in    string
		class condition.Class
		keys  []condition.OperandKey
	}{
		{`{"left":{"price":{}},"op":"gt","right":{"value":1}}`, condition.ClassStream, []condition.OperandKey{"price"}},
		{`{"left":{"value":2},"op":"gt","right":{"value":1}}`, condition.ClassStream, nil},
		{`{"all":[{"left":{"price":{}},"op":"crosses_above","right":{"value":1.085}},` +
			`{"left":{"indicator":{"name":"rsi","interval":"5min","time_period":14}},"op":"lt","right":{"value":40}},` +
			`{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"rsi","interval":"5min"}}}]}`,
			condition.ClassStream, []condition.OperandKey{"price", "rsi(5min,series_type=close,time_period=14)"}},
		{`{"left":{"price":{}},"op":"lt","right":{"indicator":{"name":"bbands","interval":"1h","output":"lower_band","sd":2.5}}}`,
			condition.ClassStream, []condition.OperandKey{"price", "bbands.lower_band(1h,ma_type=SMA,sd=2.5,series_type=close,time_period=20)"}},
		{`{"left":{"indicator":{"name":"macd","interval":"1min"}},"op":"crosses_above","right":{"indicator":{"name":"macd","interval":"1min","output":"macd_signal"}}}`,
			condition.ClassStream, []condition.OperandKey{
				"macd(1min,fast_period=12,series_type=close,signal_period=9,slow_period=26)",
				"macd.macd_signal(1min,fast_period=12,series_type=close,signal_period=9,slow_period=26)"}},
		{`{"left":{"price":{}},"op":"lt","right":{"indicator":{"name":"sma","interval":"1day","time_period":20}}}`,
			condition.ClassDaily, []condition.OperandKey{"price", "sma(1day,series_type=close,time_period=20)"}},
		{`{"left":{"field":"statistics.valuations_metrics.trailing_pe"},"op":"lt","right":{"value":30}}`,
			condition.ClassDaily, []condition.OperandKey{"statistics.valuations_metrics.trailing_pe"}},
		{`{"any":[{"news":{}},{"news":{"max_age_hours":6}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`,
			condition.ClassDaily, []condition.OperandKey{"news", "news(max_age_hours=6)", "price"}},
		{`{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"stoch","interval":"1day"}}}`,
			condition.ClassDaily, []condition.OperandKey{"price", "stoch.*(1day,fast_k_period=14,slow_d_period=3,slow_dma_type=SMA,slow_k_period=1,slow_kma_type=SMA)"}},
		{`{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"bbands","interval":"1day","output":"middle_band"}}}`,
			condition.ClassDaily, []condition.OperandKey{"price", "bbands.middle_band(1day,ma_type=SMA,sd=2,series_type=close,time_period=20)"}},
		{`{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"bbands","interval":"1day","ma_type":"ema"}}}`,
			condition.ClassDaily, []condition.OperandKey{"price", "bbands.upper_band(1day,ma_type=EMA,sd=2,series_type=close,time_period=20)"}},
	}
	for _, c := range cases {
		cond, err := p.Parse(json.RawMessage(c.in))
		if err != nil {
			t.Errorf("Parse(%s): %v", c.in, err)
			continue
		}
		if cond.Class() != c.class {
			t.Errorf("Parse(%s) class = %s, want %s", c.in, cond.Class(), c.class)
		}
		if got := cond.Operands(); !reflect.DeepEqual(got, c.keys) {
			t.Errorf("Parse(%s) operands = %q, want %q", c.in, got, c.keys)
		}
	}
}

func TestEqualOperandsHaveEqualKeys(t *testing.T) {
	p := newParser(t)
	a, err := p.Parse(json.RawMessage(`{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"lt","right":{"value":30}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.Parse(json.RawMessage(`{"left":{"indicator":{"time_period":14.0,"series_type":"CLOSE","interval":"1day","name":"rsi","output":"rsi"}},"op":"lt","right":{"value":30}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a.Operands(), b.Operands()) {
		t.Errorf("keys differ: %q vs %q", a.Operands(), b.Operands())
	}
}

func TestParseKeyRoundTrip(t *testing.T) {
	p := newParser(t)
	cond, err := p.Parse(json.RawMessage(`{"any":[
		{"news":{}}, {"news":{"max_age_hours":1.5}},
		{"left":{"price":{}},"op":"gt","right":{"field":"earnings.earnings.0.surprise_prc"}},
		{"left":{"indicator":{"name":"macd","interval":"1day","output":"macd_hist","fast_period":10}},"op":"gt","right":{"indicator":{"name":"bbands","interval":"1day","ma_type":"EMA","sd":0.5}}},
		{"left":{"indicator":{"name":"dpo","interval":"1day","centered":"true"}},"op":"gt","right":{"indicator":{"name":"maxindex","interval":"1day"}}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range cond.Operands() {
		o, err := p.ParseKey(key)
		if err != nil {
			t.Errorf("ParseKey(%s): %v", key, err)
			continue
		}
		if o.Key() != key {
			t.Errorf("ParseKey(%s).Key() = %s", key, o.Key())
		}
	}

	o, err := p.ParseKey("bbands.middle_band(1day,ma_type=EMA,sd=0.5,series_type=close,time_period=20)")
	if err != nil {
		t.Fatal(err)
	}
	want := condition.Indicator{Name: "bbands", Interval: "1day", Output: "middle_band", Local: false,
		Params: map[string]any{"ma_type": "EMA", "sd": 0.5, "series_type": "close", "time_period": 20.0}}
	if o.Kind != condition.KindIndicator || !reflect.DeepEqual(o.Indicator, want) {
		t.Errorf("ParseKey = %+v, want %+v", o, want)
	}
	if o, err := p.ParseKey("rsi(5min,series_type=close,time_period=14)"); err != nil || !o.Indicator.Local {
		t.Errorf("rsi 5min: %+v, %v; want local", o, err)
	}
	if o, err := p.ParseKey("news(max_age_hours=1.5)"); err != nil || o.Kind != condition.KindNews || o.MaxAgeHours != 1.5 {
		t.Errorf("news: %+v, %v", o, err)
	}

	for _, bad := range []condition.OperandKey{
		"", "vibes", "rsi(1day,time_period=14)", "rsi(1day,series_type=close,time_period=14", "rsi.rsi(1day,series_type=close,time_period=14)",
		"rsi(13min,series_type=close,time_period=14)", "news(7)", "adx(5min,time_period=14)",
	} {
		if o, err := p.ParseKey(bad); err == nil {
			t.Errorf("ParseKey(%q) = %+v, want error", bad, o)
		}
	}
}
