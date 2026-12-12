package service

import (
	"fmt"
	"strconv"
	"strings"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
)

// dailyInterval is the only indicator interval a daily load serves.
const dailyInterval = "1day"

// dailyOperand is an operand key read for a daily load.
type dailyOperand struct {
	key condition.OperandKey
	condition.Operand
	period int // the largest period of a local indicator
}

// parseOperand reads a canonical operand key with the condition parser. An indicator must be daily.
func parseOperand(p *condition.Parser, key condition.OperandKey) (dailyOperand, error) {
	o, err := p.ParseKey(key)
	if err != nil {
		return dailyOperand{}, err
	}
	op := dailyOperand{key: key, Operand: o}
	if o.Kind != condition.KindIndicator {
		return op, nil
	}
	if o.Indicator.Interval != dailyInterval {
		return op, fmt.Errorf("operand key %q: interval %q is not daily", key, o.Indicator.Interval)
	}
	for pn, v := range o.Indicator.Params {
		if f, ok := v.(float64); ok && strings.HasSuffix(pn, "period") {
			op.period = max(op.period, int(f))
		}
	}
	return op, nil
}

// newIndicator builds the local indicator of a parsed operand.
func (op dailyOperand) newIndicator() (indicator.Indicator, error) {
	return indicator.New(op.Indicator.Name, op.Indicator.Params)
}

// apiParams spells the indicator's parameters as query parameters.
func (op dailyOperand) apiParams() map[string]string {
	out := make(map[string]string, len(op.Indicator.Params))
	for pn, v := range op.Indicator.Params {
		switch v := v.(type) {
		case float64:
			out[pn] = strconv.FormatFloat(v, 'f', -1, 64)
		case bool:
			out[pn] = strconv.FormatBool(v)
		default:
			out[pn] = fmt.Sprint(v)
		}
	}
	return out
}
