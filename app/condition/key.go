package condition

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Kind names the kind of a keyed operand.
type Kind string

const (
	// KindPrice is the price: the latest tick on the stream, the close of the
	// latest daily candle in daily rules.
	KindPrice Kind = "price"
	// KindIndicator is a technical indicator on an interval.
	KindIndicator Kind = "indicator"
	// KindField is a fundamentals value: an endpoint and a path in its response.
	KindField Kind = "field"
	// KindNews is the news leaf; its frame value is present and non-zero on the
	// step of a fresh news item.
	KindNews Kind = "news"
)

// DefaultLine stands in an operand key for "the first line of the API answer", used
// by a multi-line indicator that the engine does not compute and that has no output.
const DefaultLine = "*"

// Operand describes an operand that a frame carries a value for, so a caller knows
// what to load. Constants have no Operand.
type Operand struct {
	Kind Kind
	// Indicator is set for KindIndicator.
	Indicator Indicator
	// Field is the endpoint, then the path in its response, for KindField.
	Field string
	// MaxAgeHours is set for KindNews: news published up to this many hours before
	// the rule was created also counts. Zero means none.
	MaxAgeHours float64
}

// Indicator is a validated indicator operand.
type Indicator struct {
	Name     string
	Interval string
	// Output is the API output name the operand reads. It is empty only for a
	// non-local multi-line indicator given without output: the daily loader reads the
	// first line of the API answer (DefaultLine in the key).
	Output string
	// Params holds every catalog parameter that has a value, the default when
	// not given: float64 for numbers, string (as the catalog spells it) or bool.
	Params map[string]any
	// Local is true when app/indicator computes it from bars; false when it is
	// fetched from the API (daily rules only).
	Local bool
}

// Key returns the canonical key of the operand. Equal operands have equal keys:
// "price", "news", "news(max_age_hours=24)", "earnings.earnings.0.surprise_prc",
// "rsi(1day,series_type=close,time_period=14)",
// "macd.macd_signal(5min,fast_period=12,series_type=close,signal_period=9,slow_period=26)".
// An indicator's output is written only when it differs from its name; the
// default line of an API-computed indicator is written as DefaultLine
// ("stoch.*(1day,...)").
func (o Operand) Key() OperandKey {
	switch o.Kind {
	case KindPrice:
		return "price"
	case KindNews:
		if o.MaxAgeHours == 0 {
			return "news"
		}
		return OperandKey("news(max_age_hours=" + formatNumber(o.MaxAgeHours) + ")")
	case KindField:
		return OperandKey(o.Field)
	}
	ind := o.Indicator
	var b strings.Builder
	b.WriteString(ind.Name)
	switch ind.Output {
	case ind.Name:
	case "":
		b.WriteString("." + DefaultLine)
	default:
		b.WriteString("." + ind.Output)
	}
	b.WriteString("(" + ind.Interval)
	for _, name := range sortedKeys(ind.Params) {
		b.WriteString("," + name + "=" + formatParam(ind.Params[name]))
	}
	b.WriteString(")")
	return OperandKey(b.String())
}

// ParseKey returns the operand of a key made by Operand.Key, validated again
// against the catalog. A key that is not canonical is an error.
func (p *Parser) ParseKey(key OperandKey) (Operand, error) {
	raw, news, err := p.keyJSON(string(key))
	if err != nil {
		return Operand{}, fmt.Errorf("operand key %q: %w", key, err)
	}
	var o operand
	if news {
		var ops []operand
		if _, err = p.parseNode("key", raw, &ops); err == nil {
			o = ops[0]
		}
	} else {
		o, err = p.parseOperand("key", raw)
	}
	if err != nil {
		return Operand{}, fmt.Errorf("operand key %q: %w", key, err)
	}
	if o.key != key {
		return Operand{}, fmt.Errorf("operand key %q is not canonical; want %q", key, o.key)
	}
	return o.desc, nil
}

// keyJSON rebuilds the JSON of an operand, or of a news leaf (news is true), from
// its key.
func (p *Parser) keyJSON(key string) (raw json.RawMessage, news bool, err error) {
	head, args, call := strings.Cut(key, "(")
	if call {
		var ok bool
		if args, ok = strings.CutSuffix(args, ")"); !ok {
			return nil, false, fmt.Errorf("missing closing parenthesis")
		}
	}
	switch {
	case key == "price":
		return json.RawMessage(`{"price":{}}`), false, nil
	case head == "news":
		leaf := map[string]any{}
		if call {
			hours, err := strconv.ParseFloat(strings.TrimPrefix(args, "max_age_hours="), 64)
			if err != nil || !strings.HasPrefix(args, "max_age_hours=") {
				return nil, true, fmt.Errorf("want news(max_age_hours=N)")
			}
			leaf["max_age_hours"] = hours
		}
		raw, err = json.Marshal(map[string]any{"news": leaf})
		return raw, true, err
	case !call:
		raw, err = json.Marshal(map[string]any{"field": key})
		return raw, false, err
	}
	name, output, hasOutput := strings.Cut(head, ".")
	parts := strings.Split(args, ",")
	ind := map[string]any{"name": name, "interval": parts[0]}
	if hasOutput && output != DefaultLine {
		ind["output"] = output
	}
	spec, _ := p.catalog.Lookup(name)
	for _, part := range parts[1:] {
		pn, text, ok := strings.Cut(part, "=")
		if !ok || slices.Contains(indicatorKeys, pn) {
			return nil, false, fmt.Errorf("bad parameter %q", part)
		}
		ind[pn] = text
		if t := spec.Parameters[pn].Type; t == "int" || t == "float" || t == "" {
			if f, err := strconv.ParseFloat(text, 64); err == nil {
				ind[pn] = f
			}
		}
	}
	raw, err = json.Marshal(map[string]any{"indicator": ind})
	return raw, false, err
}

// formatNumber writes a number in its shortest exact decimal form: 14, 0.001.
func formatNumber(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func formatParam(v any) string {
	switch v := v.(type) {
	case float64:
		return formatNumber(v)
	case bool:
		return strconv.FormatBool(v)
	case string:
		return v
	}
	return fmt.Sprint(v)
}
