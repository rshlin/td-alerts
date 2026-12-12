// Package domain holds the daily rule logic that needs no I/O: the backtest walk over daily candles.
package domain

import (
	"time"

	"td-alerts/app/condition"
)

// The backtest window, in trading days (daily candles of the symbol).
const (
	DefaultDays = 30
	MaxDays     = 365
)

// Step is the operand values at the close of one daily candle.
type Step struct {
	// Date is the candle's date (UTC midnight).
	Date  time.Time
	Frame condition.Frame
}

// Alert is one firing the backtest found.
type Alert struct {
	Symbol string
	// Date is the date of the candle that fired the rule.
	Date time.Time
	// Values are the operand values present on that candle.
	Values map[condition.OperandKey]float64
}

// Backtest walks the steps of one symbol (oldest first) and returns the alerts of the last days steps.
// The steps before the window only set the starting state: the day before the window, compared with
// the day before it, decides whether the rule is already active (design item 7). A rule fires on
// false→true; false re-arms it; an undecided step leaves the state as it is. crosses_* compare each
// step with the step before it.
func Backtest(cond *condition.Condition, symbol string, steps []Step, days int) []Alert {
	start := max(0, len(steps)-days)
	active := false
	if start >= 1 {
		var prev condition.Frame
		if start >= 2 {
			prev = steps[start-2].Frame
		}
		active = cond.Eval(prev, steps[start-1].Frame) == condition.True
	}
	var alerts []Alert
	for i := start; i < len(steps); i++ {
		var prev condition.Frame
		if i >= 1 {
			prev = steps[i-1].Frame
		}
		switch cond.Eval(prev, steps[i].Frame) {
		case condition.True:
			if !active {
				alerts = append(alerts, Alert{Symbol: symbol, Date: steps[i].Date, Values: present(steps[i].Frame)})
			}
			active = true
		case condition.False:
			active = false
		case condition.Undecided:
		}
	}
	return alerts
}

// present returns the numbers of the operands that have a value.
func present(f condition.Frame) map[condition.OperandKey]float64 {
	out := make(map[condition.OperandKey]float64, len(f))
	for k, v := range f {
		if v.State == condition.Present {
			out[k] = v.Number
		}
	}
	return out
}
