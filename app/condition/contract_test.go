package condition

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"td-alerts/app/api"
	"td-alerts/app/indicator"
)

// The server does not validate requests against the spec, so the parser is the only
// enforcement of the Condition schema. These tests feed one table through both.

func specSchemas(t *testing.T) openapi3.Schemas {
	t.Helper()
	spec, err := api.GetSpec()
	if err != nil {
		t.Fatal(err)
	}
	return spec.Components.Schemas
}

func testParser(t *testing.T) *Parser {
	t.Helper()
	c, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return NewParser(c)
}

const okCmp = `{"left":{"price":{}},"op":"gt","right":{"value":1}}`

// verdict is what a row expects.
type verdict int

const (
	accept   verdict = iota // spec and parser accept
	reject                  // spec and parser reject
	semantic                // spec accepts; the parser rejects by the catalog or the rule class
)

var contractTable = []struct {
	name string
	json string
	want verdict
}{
	// Accepted by both.
	{"comparison", okCmp, accept},
	{"crossing", `{"left":{"price":{}},"op":"crosses_above","right":{"value":1.085}}`, accept},
	{"every operator", `{"all":[` +
		`{"left":{"value":1},"op":"gt","right":{"value":0}},{"left":{"value":1},"op":"gte","right":{"value":0}},` +
		`{"left":{"value":1},"op":"lt","right":{"value":0}},{"left":{"value":1},"op":"lte","right":{"value":0}},` +
		`{"left":{"value":1},"op":"crosses_above","right":{"value":0}},{"left":{"value":1},"op":"crosses_below","right":{"value":0}}]}`, accept},
	{"all", `{"all":[` + okCmp + `]}`, accept},
	{"any in all", `{"all":[{"any":[` + okCmp + `,` + okCmp + `]},` + okCmp + `]}`, accept},
	{"rsi 1day", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":14}},"op":"lt","right":{"value":30}}`, accept},
	{"rsi 5min", `{"left":{"indicator":{"name":"rsi","interval":"5min","time_period":14}},"op":"lt","right":{"value":30}}`, accept},
	{"macd output 1min", `{"left":{"indicator":{"name":"macd","interval":"1min","output":"macd_signal","fast_period":10}},"op":"gt","right":{"value":0}}`, accept},
	{"bbands 1h", `{"left":{"price":{}},"op":"crosses_above","right":{"indicator":{"name":"bbands","interval":"1h","output":"upper_band","sd":2.5,"ma_type":"SMA"}}}`, accept},
	{"bbands EMA 1day", `{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"bbands","interval":"1day","ma_type":"EMA"}}}`, accept},
	{"adx 1day", `{"left":{"indicator":{"name":"adx","interval":"1day"}},"op":"gt","right":{"value":25}}`, accept},
	{"series_type", `{"left":{"indicator":{"name":"sma","interval":"5min","series_type":"open"}},"op":"gt","right":{"price":{}}}`, accept},
	{"field", `{"left":{"field":"earnings.earnings.0.surprise_prc"},"op":"lt","right":{"value":5}}`, accept},
	{"field vs field", `{"left":{"field":"earnings.earnings.0.eps_actual"},"op":"gt","right":{"field":"earnings.earnings.0.eps_estimate"}}`, accept},
	{"news", `{"news":{}}`, accept},
	{"news max age", `{"news":{"max_age_hours":24}}`, accept},
	{"news max age 0", `{"news":{"max_age_hours":0}}`, accept},
	{"news max age at the cap", `{"news":{"max_age_hours":720}}`, accept},
	{"news in any", `{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`, accept},

	// Rejected by both: shape.
	{"empty object", `{}`, reject},
	{"array", `[]`, reject},
	{"string", `"x"`, reject},
	{"number", `1`, reject},
	{"null", `null`, reject},
	{"unknown key", `{"foo":1}`, reject},
	{"extra key", `{"left":{"price":{}},"op":"gt","right":{"value":1},"note":"x"}`, reject},
	{"all and any", `{"all":[` + okCmp + `],"any":[` + okCmp + `]}`, reject},
	{"all and left", `{"all":[` + okCmp + `],"left":{"price":{}}}`, reject},
	{"news and op", `{"news":{},"op":"gt"}`, reject},
	{"all empty", `{"all":[]}`, reject},
	{"any empty", `{"any":[]}`, reject},
	{"all object", `{"all":{}}`, reject},
	{"all null", `{"all":null}`, reject},
	{"bad child", `{"any":[{}]}`, reject},
	{"deep missing right", `{"all":[{"any":[` + okCmp + `,{"left":{"price":{}},"op":"gt"}]}]}`, reject},
	{"missing left", `{"op":"gt","right":{"value":1}}`, reject},
	{"missing op", `{"left":{"price":{}},"right":{"value":1}}`, reject},
	{"missing right", `{"left":{"price":{}},"op":"gt"}`, reject},
	// Operators.
	{"unknown op", `{"left":{"price":{}},"op":"between","right":{"value":1}}`, reject},
	{"op case", `{"left":{"price":{}},"op":"GT","right":{"value":1}}`, reject},
	{"op number", `{"left":{"price":{}},"op":1,"right":{"value":1}}`, reject},
	{"op null", `{"left":{"price":{}},"op":null,"right":{"value":1}}`, reject},
	// Operands.
	{"operand empty", `{"left":{},"op":"gt","right":{"value":1}}`, reject},
	{"operand unknown", `{"left":{"vibes":{}},"op":"gt","right":{"value":1}}`, reject},
	{"operand two kinds", `{"left":{"price":{},"value":1},"op":"gt","right":{"value":1}}`, reject},
	{"operand extra key", `{"left":{"value":1,"x":1},"op":"gt","right":{"value":1}}`, reject},
	{"operand null", `{"left":null,"op":"gt","right":{"value":1}}`, reject},
	{"operand string", `{"left":"price","op":"gt","right":{"value":1}}`, reject},
	{"operand array", `{"left":[],"op":"gt","right":{"value":1}}`, reject},
	{"value string", `{"left":{"price":{}},"op":"gt","right":{"value":"1"}}`, reject},
	{"value null", `{"left":{"price":{}},"op":"gt","right":{"value":null}}`, reject},
	{"value bool", `{"left":{"price":{}},"op":"gt","right":{"value":true}}`, reject},
	{"value object", `{"left":{"price":{}},"op":"gt","right":{"value":{}}}`, reject},
	{"price null", `{"left":{"price":null},"op":"gt","right":{"value":1}}`, reject},
	{"price number", `{"left":{"price":1},"op":"gt","right":{"value":1}}`, reject},
	{"price array", `{"left":{"price":[]},"op":"gt","right":{"value":1}}`, reject},
	{"price key", `{"left":{"price":{"x":1}},"op":"gt","right":{"value":1}}`, reject},
	{"field empty", `{"left":{"field":""},"op":"gt","right":{"value":1}}`, reject},
	{"field number", `{"left":{"field":1},"op":"gt","right":{"value":1}}`, reject},
	{"field null", `{"left":{"field":null},"op":"gt","right":{"value":1}}`, reject},
	// Indicators.
	{"indicator null", `{"left":{"indicator":null},"op":"gt","right":{"value":1}}`, reject},
	{"indicator array", `{"left":{"indicator":[]},"op":"gt","right":{"value":1}}`, reject},
	{"indicator no name", `{"left":{"indicator":{"interval":"1day"}},"op":"gt","right":{"value":1}}`, reject},
	{"indicator no interval", `{"left":{"indicator":{"name":"rsi"}},"op":"gt","right":{"value":1}}`, reject},
	{"name number", `{"left":{"indicator":{"name":1,"interval":"1day"}},"op":"gt","right":{"value":1}}`, reject},
	{"name null", `{"left":{"indicator":{"name":null,"interval":"1day"}},"op":"gt","right":{"value":1}}`, reject},
	{"interval 13min", `{"left":{"indicator":{"name":"rsi","interval":"13min","time_period":14}},"op":"lt","right":{"value":30}}`, reject},
	{"interval case", `{"left":{"indicator":{"name":"rsi","interval":"1DAY"}},"op":"lt","right":{"value":30}}`, reject},
	{"interval number", `{"left":{"indicator":{"name":"rsi","interval":5}},"op":"lt","right":{"value":30}}`, reject},
	{"output number", `{"left":{"indicator":{"name":"macd","interval":"1day","output":1}},"op":"gt","right":{"value":0}}`, reject},
	{"output null", `{"left":{"indicator":{"name":"macd","interval":"1day","output":null}},"op":"gt","right":{"value":0}}`, reject},
	{"param bool", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":true}},"op":"gt","right":{"value":1}}`, reject},
	{"param null", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":null}},"op":"gt","right":{"value":1}}`, reject},
	{"param object", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":{}}},"op":"gt","right":{"value":1}}`, reject},
	{"param array", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":[14]}},"op":"gt","right":{"value":1}}`, reject},
	{"bool param as JSON bool", `{"left":{"indicator":{"name":"dpo","interval":"1day","centered":true}},"op":"gt","right":{"value":1}}`, reject},
	// News.
	{"news null", `{"news":null}`, reject},
	{"news bool", `{"news":true}`, reject},
	{"news key", `{"news":{"x":1}}`, reject},
	{"news negative", `{"news":{"max_age_hours":-1}}`, reject},
	{"news max age above the cap", `{"news":{"max_age_hours":720.5}}`, reject},
	{"news string hours", `{"news":{"max_age_hours":"1"}}`, reject},
	{"news extra key", `{"news":{},"x":1}`, reject},

	// Spec accepts; the catalog or the rule class rejects.
	{"unknown indicator", `{"left":{"indicator":{"name":"vibes","interval":"1day"}},"op":"gt","right":{"value":1}}`, semantic},
	{"empty name", `{"left":{"indicator":{"name":"","interval":"1day"}},"op":"gt","right":{"value":1}}`, semantic},
	{"disabled indicator", `{"left":{"indicator":{"name":"sin","interval":"1day"}},"op":"gt","right":{"value":0}}`, semantic},
	{"adx intraday", `{"left":{"indicator":{"name":"adx","interval":"5min"}},"op":"gt","right":{"value":25}}`, semantic},
	{"bbands EMA intraday", `{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"bbands","interval":"5min","ma_type":"EMA"}}}`, semantic},
	{"period 0", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":0}},"op":"gt","right":{"value":1}}`, semantic},
	{"period fraction", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":14.5}},"op":"gt","right":{"value":1}}`, semantic},
	{"period string", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":"14"}},"op":"gt","right":{"value":1}}`, semantic},
	{"sd above max", `{"left":{"indicator":{"name":"bbands","interval":"1day","sd":51}},"op":"gt","right":{"value":1}}`, semantic},
	{"unknown param", `{"left":{"indicator":{"name":"rsi","interval":"1day","foo":1}},"op":"gt","right":{"value":1}}`, semantic},
	{"series_type unknown", `{"left":{"indicator":{"name":"rsi","interval":"1day","series_type":"median"}},"op":"gt","right":{"value":1}}`, semantic},
	{"series_type number", `{"left":{"indicator":{"name":"rsi","interval":"1day","series_type":1}},"op":"gt","right":{"value":1}}`, semantic},
	{"unknown output", `{"left":{"indicator":{"name":"bbands","interval":"1day","output":"upper"}},"op":"gt","right":{"value":1}}`, semantic},
	{"stream multi-line without output", `{"left":{"indicator":{"name":"stoch","interval":"1h"}},"op":"gt","right":{"value":1}}`, semantic},
	{"bool param word", `{"left":{"indicator":{"name":"dpo","interval":"1day","centered":"yes"}},"op":"gt","right":{"value":1}}`, semantic},
	{"stream with 1day", `{"all":[{"left":{"indicator":{"name":"rsi","interval":"5min"}},"op":"lt","right":{"value":30}},{"left":{"indicator":{"name":"sma","interval":"1day"}},"op":"lt","right":{"price":{}}}]}`, semantic},
	{"stream with field", `{"all":[{"left":{"field":"statistics.valuations_metrics.trailing_pe"},"op":"lt","right":{"value":30}},{"left":{"indicator":{"name":"rsi","interval":"1min"}},"op":"lt","right":{"value":30}}]}`, semantic},
	{"stream with news", `{"any":[{"news":{}},{"left":{"indicator":{"name":"ema","interval":"1h"}},"op":"lt","right":{"price":{}}}]}`, semantic},
	{"period above the stream bound", `{"left":{"indicator":{"name":"sma","interval":"5min","time_period":99999}},"op":"gt","right":{"value":1}}`, semantic},
	{"period above the daily bound", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":1e300}},"op":"gt","right":{"value":1}}`, semantic},
	{"api period above the daily bound", `{"left":{"indicator":{"name":"adx","interval":"1day","time_period":2e6}},"op":"gt","right":{"value":1}}`, semantic},
	{"period at the stream bound", `{"left":{"indicator":{"name":"sma","interval":"5min","time_period":5000}},"op":"gt","right":{"value":1}}`, accept},
	{"period at the daily bound", `{"left":{"indicator":{"name":"rsi","interval":"1day","time_period":4635}},"op":"gt","right":{"value":1}}`, accept},
	{"field one segment", `{"left":{"field":"earnings"},"op":"gt","right":{"value":1}}`, semantic},
	{"field empty segment", `{"left":{"field":"earnings..surprise_prc"},"op":"gt","right":{"value":1}}`, semantic},
}

func TestContractSpecAndParserAgree(t *testing.T) {
	schema := specSchemas(t)["Condition"].Value
	p := testParser(t)
	for _, row := range contractTable {
		t.Run(row.name, func(t *testing.T) {
			var doc any
			if err := json.Unmarshal([]byte(row.json), &doc); err != nil {
				t.Fatalf("bad test JSON: %v", err)
			}
			specErr := schema.VisitJSON(doc)
			_, parseErr := p.Parse(json.RawMessage(row.json))
			specOK, parseOK := specErr == nil, parseErr == nil
			switch row.want {
			case accept:
				if !specOK || !parseOK {
					t.Errorf("want both to accept; spec: %v; parser: %v", specErr, parseErr)
				}
			case reject:
				if specOK || parseOK {
					t.Errorf("want both to reject; spec: %v; parser: %v", specErr, parseErr)
				}
			case semantic:
				if !specOK || parseOK {
					t.Errorf("want spec to accept and parser to reject; spec: %v; parser: %v", specErr, parseErr)
				}
			}
		})
	}
}

func TestRegistriesMatchSpecEnums(t *testing.T) {
	schemas := specSchemas(t)
	enum := func(name string) []string {
		var out []string
		for _, v := range schemas[name].Value.Enum {
			out = append(out, v.(string))
		}
		return out
	}
	// required[0] of each oneOf branch names the branch.
	branches := func(name string) []string {
		var out []string
		for _, ref := range schemas[name].Value.OneOf {
			out = append(out, ref.Value.Required[0])
		}
		return out
	}

	if got, want := operatorNames(), enum("Operator"); !slices.Equal(got, want) {
		t.Errorf("operators = %v, spec %v", got, want)
	}
	if got, want := intervalNames(), enum("Interval"); !slices.Equal(got, want) {
		t.Errorf("intervals = %v, spec %v", got, want)
	}
	if got, want := operandNames(), branches("Operand"); !slices.Equal(got, want) {
		t.Errorf("operands = %v, spec %v", got, want)
	}
	// Condition branches: all, any, a comparison (required left, op, right), news.
	if got, want := branches("Condition"), []string{"all", "any", "left", "news"}; !slices.Equal(got, want) {
		t.Errorf("condition branches = %v, want %v", got, want)
	}
	var keys []string
	for _, ref := range schemas["Condition"].Value.OneOf {
		keys = append(keys, ref.Value.Required...)
	}
	slices.Sort(keys)
	if want := slices.Sorted(slices.Values(conditionKeys)); !slices.Equal(keys, want) {
		t.Errorf("condition keys in spec = %v, parser %v", keys, want)
	}

	ind := schemas["Indicator"].Value
	if got, want := sortedKeys(ind.Properties), slices.Sorted(slices.Values(indicatorKeys)); !slices.Equal(got, want) {
		t.Errorf("indicator properties = %v, parser %v", got, want)
	}
	// The spec names the intraday indicators in its description; the parser allows
	// exactly the catalog's local ones there.
	p := testParser(t)
	if len(p.local) != 6 {
		t.Fatalf("local indicators = %v", p.local)
	}
	for _, name := range p.local {
		if !strings.Contains(ind.Description, "`"+name+"`") {
			t.Errorf("spec Indicator description does not name %q", name)
		}
	}
}

func TestLookbackBoundMessages(t *testing.T) {
	p := testParser(t)
	cases := []struct{ ind, want string }{
		{`{"name":"sma","interval":"5min","time_period":99999}`,
			"condition.left.indicator.time_period: sma needs 99999 closed candles; the engine keeps at most 5000, use a smaller period"},
		{`{"name":"rsi","interval":"1day","time_period":1e300}`,
			"condition.left.indicator.time_period: rsi needs 1e+300 closed candles; the engine keeps at most 4635, use a smaller period"},
		{`{"name":"adx","interval":"1day","time_period":2e6}`,
			"condition.left.indicator.time_period: adx needs 2000000 closed candles; the engine keeps at most 4635, use a smaller period"},
		{`{"name":"rsi","interval":"1day","time_period":4636}`,
			"condition.left.indicator.time_period: rsi needs 4636 closed candles; the engine keeps at most 4635, use a smaller period"},
		{`{"name":"macd","interval":"1min","slow_period":4992,"signal_period":9}`,
			"condition.left.indicator.slow_period: macd needs 5001 closed candles; the engine keeps at most 5000, use a smaller period"},
		{`{"name":"macd","interval":"1min","slow_period":4991,"signal_period":9}`, ""},
	}
	for _, c := range cases {
		_, err := p.Parse(json.RawMessage(`{"left":{"indicator":` + c.ind + `},"op":"gt","right":{"value":1}}`))
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.ind, got, c.want)
		}
	}
}
