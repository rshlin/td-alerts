package domain

import (
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
	rules "td-alerts/app/rules/domain"
)

// Progress is where a live daily rule stands on one symbol.
type Progress struct {
	// Active is true while the condition holds since it last fired.
	Active bool
	// Cursor is the date of the last candle checked; zero means none yet (a new rule).
	Cursor time.Time
}

// Live checks a daily rule on the closed candles of one symbol (steps, oldest first) that come after
// the cursor, with the same rules as the backtest: it fires on false→true, false re-arms it, and
// crosses_* compare each candle with the one before it. A rule never checked before (zero cursor)
// is checked only on the latest closed candle (design item 3), starting from p.Active.
//
// An undecided candle stops the walk: the rule neither fires nor re-arms, and the cursor stays
// before that candle, so it is checked again on the next pass (design item 4). The result is the
// new progress and the alerts, oldest first; their values are the rule's operands present on the
// candle that fired.
func Live(cond *condition.Condition, symbol string, p Progress, steps []Step) (Progress, []Alert) {
	start := len(steps) - 1
	if !p.Cursor.IsZero() {
		start = len(steps)
		for i, s := range steps {
			if s.Date.After(p.Cursor) {
				start = i
				break
			}
		}
	}
	keys := cond.Operands()
	var fired []Alert
	for i := max(start, 0); i < len(steps); i++ {
		var prev condition.Frame
		if i >= 1 {
			prev = steps[i-1].Frame
		}
		switch cond.Eval(prev, steps[i].Frame) {
		case condition.True:
			if !p.Active {
				fired = append(fired, Alert{Symbol: symbol, Date: steps[i].Date, Values: presentOf(steps[i].Frame, keys)})
			}
			p.Active = true
		case condition.False:
			p.Active = false
		default:
			return p, fired
		}
		p.Cursor = steps[i].Date
	}
	return p, fired
}

// presentOf returns the numbers of the given operands that have a value in f.
func presentOf(f condition.Frame, keys []condition.OperandKey) map[condition.OperandKey]float64 {
	out := make(map[condition.OperandKey]float64, len(keys))
	for _, k := range keys {
		if v := f[k]; v.State == condition.Present {
			out[k] = v.Number
		}
	}
	return out
}

// Cursor is the last daily candle checked for a rule on a symbol.
type Cursor struct {
	RuleID, Symbol string
	// Date is the candle's date (UTC midnight).
	Date time.Time
}

// Commit is what one pass over a symbol writes in one transaction: the alerts it fired, the new
// state of each rule it moved and the cursors. Rows of a rule deleted meanwhile are skipped.
type Commit struct {
	Alerts  []alerts.Alert
	States  []rules.RuleState
	Cursors []Cursor
}

// Empty reports whether the commit writes nothing.
func (c Commit) Empty() bool {
	return len(c.Alerts) == 0 && len(c.States) == 0 && len(c.Cursors) == 0
}
