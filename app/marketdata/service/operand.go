package service

import (
	"fmt"
	"strconv"
	"strings"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
)

type operandKind uint8

const (
	opPrice  operandKind = iota + 1
	opLocal              // an indicator computed here from the daily series
	opRemote             // an indicator fetched from its API endpoint
	opField
	opNews
)

// dailyOperand is an operand key read for a daily load.
type dailyOperand struct {
	key    condition.OperandKey
	kind   operandKind
	name   string            // indicator name
	output string            // indicator output read
	params map[string]string // indicator parameters as the key spells them
	field  string            // the whole field, endpoint first
	period int               // the largest period of a local indicator
}

// dailyInterval is the only indicator interval a daily load serves.
const dailyInterval = "1day"

// parseOperand reads a canonical operand key: "price", "news" or "news(...)", an indicator
// "name[.output](interval,param=value,...)", and anything else is a field. A local indicator whose
// parameters app/indicator does not compute (bbands with ma_type EMA) is fetched from the API.
func parseOperand(cat indicator.Catalog, key condition.OperandKey) (dailyOperand, error) {
	s := string(key)
	op := dailyOperand{key: key}
	head, args, call := strings.Cut(s, "(")
	switch {
	case s == "price":
		op.kind = opPrice
		return op, nil
	case head == "news":
		op.kind = opNews
		return op, nil
	case !call:
		op.kind, op.field = opField, s
		return op, nil
	}
	args, ok := strings.CutSuffix(args, ")")
	if !ok {
		return op, fmt.Errorf("operand key %q: missing closing parenthesis", key)
	}
	name, output, _ := strings.Cut(head, ".")
	if output == "" {
		output = name
	}
	spec, ok := cat.Lookup(name)
	if !ok {
		return op, fmt.Errorf("operand key %q: unknown indicator %q", key, name)
	}
	parts := strings.Split(args, ",")
	if parts[0] != dailyInterval {
		return op, fmt.Errorf("operand key %q: interval %q is not daily", key, parts[0])
	}
	op.name, op.output, op.params = name, output, map[string]string{}
	for _, part := range parts[1:] {
		pn, text, ok := strings.Cut(part, "=")
		if !ok || pn == "" {
			return op, fmt.Errorf("operand key %q: bad parameter %q", key, part)
		}
		op.params[pn] = text
	}
	typed, err := typedParams(spec, op.params)
	if err != nil {
		return op, fmt.Errorf("operand key %q: %w", key, err)
	}
	op.kind = opRemote
	if spec.Local {
		if _, err := indicator.New(name, typed); err == nil {
			op.kind = opLocal
			for pn, v := range typed {
				if f, ok := v.(float64); ok && strings.HasSuffix(pn, "period") {
					op.period = max(op.period, int(f))
				}
			}
		}
	}
	return op, nil
}

// typedParams converts the parameters a key spells as text to the types of the catalog.
func typedParams(spec indicator.Spec, params map[string]string) (map[string]any, error) {
	typed := make(map[string]any, len(params))
	for pn, text := range params {
		typed[pn] = text
		if t := spec.Parameters[pn].Type; t == "int" || t == "float" {
			f, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return nil, fmt.Errorf("parameter %s=%q is not a number", pn, text)
			}
			typed[pn] = f
		}
	}
	return typed, nil
}

// newIndicator builds the local indicator of a parsed operand.
func (op dailyOperand) newIndicator(cat indicator.Catalog) (indicator.Indicator, error) {
	spec, _ := cat.Lookup(op.name)
	typed, err := typedParams(spec, op.params)
	if err != nil {
		return nil, err
	}
	return indicator.New(op.name, typed)
}
