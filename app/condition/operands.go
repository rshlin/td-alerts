package condition

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"td-alerts/app/indicator"
)

// operand is one parsed side of a comparison (or a news leaf).
type operand struct {
	// key is empty for a constant.
	key      OperandKey
	constant float64
	desc     Operand
	// class is empty when the operand fits both classes (value, price).
	class Class
	// path and what point at the element that sets the class, for error messages.
	path, what string
}

func (o operand) value(f Frame) Value {
	if o.key == "" {
		return Of(o.constant)
	}
	return f[o.key]
}

// operandKind is one entry of the operand registry: the JSON key of the operand and
// its parser, which sets the operand's key and class. A new operand is one entry.
type operandKind struct {
	name  string
	parse func(p *Parser, path string, raw json.RawMessage) (operand, error)
}

// operandKinds is the operand registry, in the order error messages list them.
var operandKinds = []operandKind{
	{name: "value", parse: parseValue},
	{name: "price", parse: parsePrice},
	{name: "indicator", parse: (*Parser).parseIndicator},
	{name: "field", parse: parseField},
}

func operandNames() []string {
	names := make([]string, len(operandKinds))
	for i, k := range operandKinds {
		names[i] = k.name
	}
	return names
}

func (p *Parser) parseOperand(path string, raw json.RawMessage) (operand, error) {
	obj, err := object(path, raw)
	if err != nil {
		return operand{}, err
	}
	names := operandNames()
	keys := sortedKeys(obj)
	for _, k := range keys {
		if !slices.Contains(names, k) {
			return operand{}, errorf(path, "unknown key %q; allowed: %s", k, strings.Join(names, ", "))
		}
	}
	switch len(keys) {
	case 0:
		return operand{}, errorf(path, "empty; use one of %s", strings.Join(names, ", "))
	case 1:
	default:
		return operand{}, errorf(path, "has both %q and %q; an operand is exactly one of %s", keys[0], keys[1], strings.Join(names, ", "))
	}
	for _, k := range operandKinds {
		if k.name == keys[0] {
			return k.parse(p, path+"."+k.name, obj[k.name])
		}
	}
	panic("unreachable: operand name checked above")
}

func parseValue(_ *Parser, path string, raw json.RawMessage) (operand, error) {
	v, err := number(path, raw)
	if err != nil {
		return operand{}, err
	}
	return operand{constant: v}, nil
}

func parsePrice(_ *Parser, path string, raw json.RawMessage) (operand, error) {
	obj, err := object(path, raw)
	if err != nil {
		return operand{}, err
	}
	if err := onlyKeys(path, obj); err != nil {
		return operand{}, err
	}
	desc := Operand{Kind: KindPrice}
	return operand{key: desc.Key(), desc: desc}, nil
}

// fieldPath is the endpoint followed by at least one step of the path in its response.
var fieldPath = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)+$`)

func parseField(_ *Parser, path string, raw json.RawMessage) (operand, error) {
	s, err := str(path, raw)
	if err != nil {
		return operand{}, err
	}
	if !fieldPath.MatchString(s) {
		return operand{}, errorf(path,
			"%q is not a path; use the endpoint, then the path in its response separated by dots, for example earnings.earnings.0.surprise_prc", s)
	}
	desc := Operand{Kind: KindField, Field: s}
	return operand{key: desc.Key(), desc: desc, class: ClassDaily, path: path, what: "field"}, nil
}

// interval is one supported indicator interval and the class it gives a rule.
type interval struct {
	name  string
	class Class
}

// intervals is the interval registry, in the order error messages list them.
var intervals = []interval{
	{name: "1min", class: ClassStream},
	{name: "5min", class: ClassStream},
	{name: "1h", class: ClassStream},
	{name: "1day", class: ClassDaily},
}

func intervalNames() []string {
	names := make([]string, len(intervals))
	for i, iv := range intervals {
		names[i] = iv.name
	}
	return names
}

// localVariants pins the parameters a local indicator needs to be computed here;
// another value (bbands with ma_type EMA) is fetched from the API, so daily only.
var localVariants = map[string]map[string]string{
	"bbands": {"ma_type": "SMA"},
}

// indicatorKeys are the keys of an indicator operand that are not parameters.
var indicatorKeys = []string{"name", "interval", "output"}

func (p *Parser) parseIndicator(path string, raw json.RawMessage) (operand, error) {
	obj, err := object(path, raw)
	if err != nil {
		return operand{}, err
	}
	nameRaw, ok := obj["name"]
	if !ok {
		return operand{}, errorf(path+".name", "missing")
	}
	name, err := str(path+".name", nameRaw)
	if err != nil {
		return operand{}, err
	}
	spec, ok := p.catalog.Lookup(name)
	if !ok || !spec.Enabled {
		return operand{}, errorf(path+".name", "%q is not a known indicator; use one of %s", name, strings.Join(p.names, ", "))
	}

	ivRaw, ok := obj["interval"]
	if !ok {
		return operand{}, errorf(path+".interval", "missing; use %s", oneOf(intervalNames()))
	}
	ivName, err := str(path+".interval", ivRaw)
	if err != nil {
		return operand{}, err
	}
	i := slices.IndexFunc(intervals, func(iv interval) bool { return iv.name == ivName })
	if i < 0 {
		return operand{}, errorf(path+".interval", "%q is not supported; use %s", ivName, oneOf(intervalNames()))
	}
	iv := intervals[i]
	if iv.class == ClassStream && !spec.Local {
		return operand{}, errorf(path+".name", "%q is not supported on %s; on 1min, 5min and 1h use %s, or use 1day for %s",
			name, iv.name, oneOf(p.local), name)
	}

	paramNames := sortedKeys(spec.Parameters)
	allowed := append(slices.Clone(indicatorKeys), paramNames...)
	for _, k := range sortedKeys(obj) {
		if !slices.Contains(allowed, k) {
			return operand{}, errorf(path, "unknown key %q; %s takes %s", k, name, strings.Join(allowed, ", "))
		}
	}

	output, err := resolveOutput(path+".output", name, spec, obj["output"])
	if err != nil {
		return operand{}, err
	}

	params := make(map[string]any, len(paramNames))
	for _, pn := range paramNames {
		par := spec.Parameters[pn]
		raw, given := obj[pn]
		if !given {
			if par.Default != nil {
				params[pn] = par.Default
			}
			continue
		}
		v, err := paramValue(path+"."+pn, par.Type, par.Range, par.Min, par.Max, raw)
		if err != nil {
			return operand{}, err
		}
		params[pn] = v
	}
	if err := checkLookback(path, name, iv.class, params); err != nil {
		return operand{}, err
	}

	local := spec.Local
	for pn, want := range localVariants[name] {
		if params[pn] == want {
			continue
		}
		local = false
		if iv.class == ClassStream {
			return operand{}, errorf(path+"."+pn, "%v is only supported in daily rules (interval 1day); on %s %s needs %s %s",
				quoteParam(params[pn]), iv.name, name, pn, want)
		}
	}

	desc := Operand{Kind: KindIndicator, Indicator: Indicator{
		Name: name, Interval: iv.name, Output: output, Params: params, Local: local,
	}}
	return operand{
		key: desc.Key(), desc: desc, class: iv.class,
		path: path + ".interval", what: fmt.Sprintf("%q indicator", iv.name),
	}, nil
}

// resolveOutput returns the output an operand reads. Without one, a single-output indicator reads its
// output, a local one its DefaultOutput, and any other multi-line indicator reads the first line of the
// API answer, which only the loader knows: "" (a daily rule only; the caller rejects the stream).
func resolveOutput(path, name string, spec indicator.Spec, raw json.RawMessage) (string, error) {
	outputs := spec.Outputs
	if raw == nil {
		switch {
		case len(outputs) == 1:
			return outputs[0], nil
		case spec.Local:
			return indicator.DefaultOutput(name), nil
		}
		return "", nil
	}
	out, err := str(path, raw)
	if err != nil {
		return "", err
	}
	if !slices.Contains(outputs, out) {
		return "", errorf(path, "%q is not an output of %s; use %s", out, name, oneOf(outputs))
	}
	return out, nil
}

// paramValue validates a given indicator parameter against its catalog entry and
// returns it as float64, string or bool. The API spec allows a number or a string,
// so a boolean parameter is given as the string "true" or "false".
func paramValue(path, typ string, rng []string, lo, hi *float64, raw json.RawMessage) (any, error) {
	switch typ {
	case "int", "float":
		v, err := number(path, raw)
		if err != nil {
			return nil, err
		}
		if typ == "int" && v != math.Trunc(v) {
			return nil, errorf(path, "%s is not a whole number", formatNumber(v))
		}
		if (lo != nil && v < *lo) || (hi != nil && v > *hi) {
			return nil, errorf(path, "%s is out of range; use %s", formatNumber(v), describeRange(lo, hi))
		}
		return v, nil
	case "string":
		s, err := str(path, raw)
		if err != nil {
			return nil, err
		}
		if len(rng) == 0 {
			return s, nil
		}
		for _, r := range rng {
			if strings.EqualFold(r, s) {
				return r, nil
			}
		}
		return nil, errorf(path, "%q is not supported; use %s", s, oneOf(rng))
	case "bool":
		s, err := str(path, raw)
		if err != nil || (s != "true" && s != "false") {
			return nil, errorf(path, `must be "true" or "false"`)
		}
		return s == "true", nil
	}
	switch jsonKind(raw) {
	case "number":
		return number(path, raw)
	case "string":
		return str(path, raw)
	}
	return nil, errorf(path, "must be a number or a string, got %s", jsonKind(raw))
}

func describeRange(lo, hi *float64) string {
	switch {
	case lo != nil && hi != nil:
		return fmt.Sprintf("a value from %s to %s", formatNumber(*lo), formatNumber(*hi))
	case lo != nil:
		return fmt.Sprintf("a value of at least %s", formatNumber(*lo))
	}
	return fmt.Sprintf("a value of at most %s", formatNumber(*hi))
}

func quoteParam(v any) string {
	if s, ok := v.(string); ok {
		return fmt.Sprintf("%q", s)
	}
	return formatParam(v)
}

// dailyMargin is the number of daily candles kept back from indicator.MaxBars: the
// API serves at most MaxBars rows per call, and the daily loader asks for its window
// of days (up to a year) on top of the indicator's look-back.
const dailyMargin = 365

// checkLookback rejects an indicator whose look-back exceeds the candles the engine
// keeps (stream intervals) or the API serves (1day), whether it is computed locally
// or by the API.
func checkLookback(path, name string, class Class, params map[string]any) error {
	most := indicator.MaxBars
	if class == ClassDaily {
		most -= dailyMargin
	}
	param, n := indicator.LookbackParam(name, params)
	if n <= most {
		return nil
	}
	need := strconv.Itoa(n)
	if v, ok := params[param].(float64); ok && v > float64(n) {
		need = strconv.FormatFloat(v, 'g', -1, 64) // clamped by LookbackParam
	}
	return errorf(path+"."+param, "%s needs %s closed candles; the engine keeps at most %d, use a smaller period",
		name, need, most)
}
