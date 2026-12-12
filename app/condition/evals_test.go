package condition_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
)

// testdata/public_cases.json and testdata/public_candles.json are copies of the
// task's public evals (twelvedata/hackathon-backend, evals/ at a2362a2).

func newParser(t *testing.T) *condition.Parser {
	t.Helper()
	c, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return condition.NewParser(c)
}

func readJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

type evalCase struct {
	ID           string `json:"id"`
	ExpectStatus int    `json:"expect_status"`
	RawBody      string `json:"raw_body"`
	Body         struct {
		Condition json.RawMessage `json:"condition"`
	} `json:"body"`
	Rule struct {
		Symbols   []string        `json:"symbols"`
		Condition json.RawMessage `json:"condition"`
	} `json:"rule"`
	Expected []struct {
		Symbol string `json:"symbol"`
		Date   string `json:"date"`
	} `json:"expected"`
}

type publicCases struct {
	Validation   []evalCase `json:"validation"`
	Daily        []evalCase `json:"daily"`
	Fundamentals []evalCase `json:"fundamentals"`
}

// TestPublicValidationCases: V01–V04 fail in the parser, V07 and V08 pass with their
// class. V05 (empty symbols) has a valid condition: the rules service rejects it. V06
// is not JSON at all; the parser rejects such input too.
func TestPublicValidationCases(t *testing.T) {
	p := newParser(t)
	var cases publicCases
	readJSON(t, "public_cases.json", &cases)
	want := map[string]struct {
		accept bool
		class  condition.Class
		err    string
	}{
		"V01": {err: `condition.left.indicator.interval: "13min" is not supported; use 1min, 5min, 1h or 1day`},
		"V02": {err: `condition.op: "between" is not supported; use gt, gte, lt, lte, crosses_above or crosses_below`},
		"V03": {err: `condition.left: unknown key "vibes"; allowed: value, price, indicator, field`},
		"V04": {err: `condition.right: missing`},
		"V05": {accept: true, class: condition.ClassStream},
		"V06": {err: `condition: not valid JSON`},
		"V07": {accept: true, class: condition.ClassDaily},
		"V08": {accept: true, class: condition.ClassStream},
	}
	if len(cases.Validation) != len(want) {
		t.Fatalf("%d validation cases, want %d", len(cases.Validation), len(want))
	}
	for _, c := range cases.Validation {
		t.Run(c.ID, func(t *testing.T) {
			raw := c.Body.Condition
			if c.RawBody != "" {
				raw = json.RawMessage(c.RawBody)
			}
			w := want[c.ID]
			got, err := p.Parse(raw)
			if w.accept {
				if err != nil {
					t.Fatalf("Parse: %v", err)
				}
				if got.Class() != w.class {
					t.Errorf("class = %s, want %s", got.Class(), w.class)
				}
				return
			}
			if c.ExpectStatus != 400 {
				t.Fatalf("case expects %d", c.ExpectStatus)
			}
			if err == nil || err.Error() != w.err {
				t.Errorf("err = %v, want %s", err, w.err)
			}
		})
	}
}

type candleRow struct {
	Date  string  `json:"date"`
	Close float64 `json:"close"`
	RSI   float64 `json:"rsi_14"`
	SMA   float64 `json:"sma_20"`
}

type publicCandles struct {
	Windows map[string]struct {
		From string `json:"from"`
	} `json:"windows"`
	Candles  map[string][]candleRow `json:"candles"`
	Earnings map[string]any         `json:"earnings"`
}

// TestPublicDailyCases runs D01–D13 and F01–F03 through a tiny daily driver: the
// day before the window sets the starting state, an alert fires on false→true, an
// undecided step changes nothing.
func TestPublicDailyCases(t *testing.T) {
	p := newParser(t)
	var cases publicCases
	readJSON(t, "public_cases.json", &cases)
	var data publicCandles
	readJSON(t, "public_candles.json", &data)

	all := append(append([]evalCase(nil), cases.Daily...), cases.Fundamentals...)
	if len(all) != 16 {
		t.Fatalf("%d daily and fundamentals cases, want 16", len(all))
	}
	for _, c := range all {
		t.Run(c.ID, func(t *testing.T) {
			cond, err := p.Parse(c.Rule.Condition)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			// A price-only rule lives on the stream; backtest runs it on daily closes.
			wantClass := condition.ClassDaily
			if reflect.DeepEqual(cond.Operands(), []condition.OperandKey{"price"}) {
				wantClass = condition.ClassStream
			}
			if cond.Class() != wantClass {
				t.Errorf("class = %s, want %s", cond.Class(), wantClass)
			}
			var got, want []string
			for _, e := range c.Expected {
				want = append(want, e.Symbol+" "+e.Date)
			}
			for _, symbol := range c.Rule.Symbols {
				rows := data.Candles[symbol]
				start := -1
				for i, r := range rows {
					if r.Date == data.Windows[symbol].From {
						start = i
					}
				}
				if start < 2 {
					t.Fatalf("%s: window start %d", symbol, start)
				}
				frame := func(i int) condition.Frame {
					return dailyFrame(t, p, cond.Operands(), rows[i], data.Earnings[symbol])
				}
				active := cond.Eval(frame(start-2), frame(start-1)) == condition.True
				for i := start; i < len(rows); i++ {
					switch cond.Eval(frame(i-1), frame(i)) {
					case condition.True:
						if !active {
							got = append(got, symbol+" "+rows[i].Date)
						}
						active = true
					case condition.False:
						active = false
					}
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("alerts = %v\nwant %v", got, want)
			}
		})
	}
}

// dailyFrame fills the frame of one candle: price, rsi 14 and sma 20 from the row,
// fields from the earnings response (absent when the symbol has none, as for SPY).
func dailyFrame(t *testing.T, p *condition.Parser, keys []condition.OperandKey, row candleRow, earnings any) condition.Frame {
	t.Helper()
	f := condition.Frame{}
	for _, key := range keys {
		o, err := p.ParseKey(key)
		if err != nil {
			t.Fatal(err)
		}
		switch o.Kind {
		case condition.KindPrice:
			f[key] = condition.Of(row.Close)
		case condition.KindIndicator:
			switch ind := o.Indicator; fmt.Sprint(ind.Name, ind.Params["time_period"]) {
			case "rsi14":
				f[key] = condition.Of(row.RSI)
			case "sma20":
				f[key] = condition.Of(row.SMA)
			default:
				t.Fatalf("no data for %s", key)
			}
		case condition.KindField:
			f[key] = resolveField(o.Field, earnings)
		default:
			t.Fatalf("no data for %s", key)
		}
	}
	return f
}

// resolveField walks an earnings.* path through the earnings response.
func resolveField(path string, earnings any) condition.Value {
	segs := strings.Split(path, ".")
	if segs[0] != "earnings" || earnings == nil {
		return condition.None()
	}
	cur := earnings
	for _, s := range segs[1:] {
		switch v := cur.(type) {
		case map[string]any:
			cur = v[s]
		case []any:
			i, err := strconv.Atoi(s)
			if err != nil || i < 0 || i >= len(v) {
				return condition.None()
			}
			cur = v[i]
		default:
			return condition.None()
		}
	}
	if n, ok := cur.(float64); ok {
		return condition.Of(n)
	}
	return condition.None()
}

func TestParseErrorIsTyped(t *testing.T) {
	_, err := newParser(t).Parse(json.RawMessage(`{"all":[]}`))
	var ce *condition.Error
	if !errors.As(err, &ce) || ce.Path != "condition.all" {
		t.Fatalf("err = %#v, want *condition.Error at condition.all", err)
	}
}
