// Package domain decides news steps: which press releases are fresh for a rule, and whether a rule
// fires on one (design "Семантика", item 12).
package domain

import (
	"slices"
	"strings"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
)

// MinLookback is the shortest look back before a rule's creation: the list asked for starts at
// least this long before it.
const MinLookback = 24 * time.Hour

// Leaf is one news leaf of a condition: its operand key and its max_age_hours (zero when not set).
type Leaf struct {
	Key    condition.OperandKey
	MaxAge time.Duration
}

// Rule is a rule with at least one news leaf, ready to check.
type Rule struct {
	ID, UserID string
	Cond       *condition.Condition
	Created    time.Time
	Leaves     []Leaf
	// Keys are the rule's other operands, read from the latest closed daily candle.
	Keys []condition.OperandKey
}

// Start is the first datetime the rule looks at: creation − max(24 h, the largest max_age_hours).
func (r Rule) Start() time.Time {
	back := MinLookback
	for _, l := range r.Leaves {
		back = max(back, l.MaxAge)
	}
	return r.Created.Add(-back)
}

// Item is one English press release of a symbol.
type Item struct {
	ID, Title, URL string
	Time           time.Time
}

// English reports whether a release is in English: one of its language tags starts with "en".
func English(languages []string) bool {
	return slices.ContainsFunc(languages, func(l string) bool {
		return len(l) >= 2 && strings.EqualFold(l[:2], "en")
	})
}

// Progress is what is stored for a rule on a symbol.
type Progress struct {
	// Taken is true once the initial list (the baseline) is stored.
	Taken bool
	// Baseline holds the ids of the initial list that have not been decided yet.
	Baseline map[string]bool
	// Seen holds the ids already decided on a news step (fired or not).
	Seen map[string]bool
}

// Fired is one firing on a news step.
type Fired struct {
	Item Item
	// Values are the rule's other operands present on the candle the step was read with.
	Values map[condition.OperandKey]float64
}

// Outcome is what a news step decides for one rule on one symbol.
type Outcome struct {
	// TakeBaseline is true when this step takes the initial list; Baseline holds its ids (maybe none).
	TakeBaseline bool
	Baseline     []string
	// Seen are the ids decided on this step, in Fired too when they fired.
	Seen  []string
	Fired []Fired
}

// Step checks a rule on the complete list of a symbol's English press releases. prev and cur are the
// rule's other operands on the candle before the latest closed one and on the latest (a missing key
// is unknown).
//
// When the baseline is not taken yet, every listed id since Start becomes the baseline. An item is
// fresh for a leaf when its id is not in the baseline, or its datetime is not before creation −
// max_age_hours. For each fresh item not seen yet the condition is evaluated with the news (the
// leaves it is fresh for are true) and without it (every leaf false): it fires when the first is true
// and the second false. A decided item is seen; an undecided one is left for the next step. Items
// are taken oldest first.
func Step(r Rule, p Progress, items []Item, prev, cur condition.Frame) Outcome {
	var out Outcome
	window, fresh := r.fresh(p, items)
	if !p.Taken {
		out.TakeBaseline = true
		out.Baseline = make([]string, 0, len(window))
		for _, it := range window {
			out.Baseline = append(out.Baseline, it.ID)
		}
	}
	without := withLeaves(cur, r.Leaves, nil)
	before := withLeaves(prev, r.Leaves, nil)
	for _, it := range window {
		leaves := fresh[it.ID]
		if len(leaves) == 0 {
			continue
		}
		with := r.Cond.Eval(before, withLeaves(cur, r.Leaves, leaves))
		alone := r.Cond.Eval(before, without)
		if with == condition.Undecided || alone == condition.Undecided {
			continue
		}
		out.Seen = append(out.Seen, it.ID)
		if with == condition.True && alone == condition.False {
			out.Fired = append(out.Fired, Fired{Item: it, Values: present(cur, r.Keys)})
		}
	}
	return out
}

// Pending reports whether a step would evaluate the rule on some item: one that is fresh and not seen.
func Pending(r Rule, p Progress, items []Item) bool {
	_, fresh := r.fresh(p, items)
	return len(fresh) > 0
}

// fresh returns the items since Start, oldest first and one per id, and for each one not seen yet the
// leaves it is fresh for (ids fresh for none are left out).
func (r Rule) fresh(p Progress, items []Item) ([]Item, map[string]map[condition.OperandKey]bool) {
	start := r.Start()
	window := make([]Item, 0, len(items))
	listed := map[string]bool{}
	for _, it := range items {
		if !it.Time.Before(start) && !listed[it.ID] {
			listed[it.ID] = true
			window = append(window, it)
		}
	}
	slices.SortStableFunc(window, func(a, b Item) int { return a.Time.Compare(b.Time) })
	baseline := p.Baseline
	if !p.Taken {
		baseline = listed // this step takes the baseline: everything listed is in it
	}
	fresh := map[string]map[condition.OperandKey]bool{}
	for _, it := range window {
		if p.Seen[it.ID] {
			continue
		}
		for _, l := range r.Leaves {
			if !baseline[it.ID] || !it.Time.Before(r.Created.Add(-l.MaxAge)) {
				if fresh[it.ID] == nil {
					fresh[it.ID] = map[condition.OperandKey]bool{}
				}
				fresh[it.ID][l.Key] = true
			}
		}
	}
	return window, fresh
}

// withLeaves returns a copy of f with every news leaf set: 1 when fresh has it, else 0.
func withLeaves(f condition.Frame, leaves []Leaf, fresh map[condition.OperandKey]bool) condition.Frame {
	out := make(condition.Frame, len(f)+len(leaves))
	for k, v := range f {
		out[k] = v
	}
	for _, l := range leaves {
		out[l.Key] = condition.Of(0)
		if fresh[l.Key] {
			out[l.Key] = condition.Of(1)
		}
	}
	return out
}

func present(f condition.Frame, keys []condition.OperandKey) map[condition.OperandKey]float64 {
	out := make(map[condition.OperandKey]float64, len(keys))
	for _, k := range keys {
		if v := f[k]; v.State == condition.Present {
			out[k] = v.Number
		}
	}
	return out
}

// Mark is a decided news id of a rule on a symbol.
type Mark struct{ RuleID, Symbol, ID string }

// Baseline is the initial list of a rule on a symbol, written once with its "taken" marker.
type Baseline struct {
	RuleID, Symbol string
	IDs            []string
}

// Commit is what one news step over a symbol writes in one transaction: the alerts, the baselines
// taken and the ids decided. Rows of a rule deleted meanwhile are skipped.
type Commit struct {
	Alerts    []alerts.Alert
	Baselines []Baseline
	Seen      []Mark
}

// Empty reports whether the commit writes nothing.
func (c Commit) Empty() bool {
	return len(c.Alerts) == 0 && len(c.Baselines) == 0 && len(c.Seen) == 0
}
