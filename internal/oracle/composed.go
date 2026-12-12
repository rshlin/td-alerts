package oracle

import (
	"fmt"
	"math"

	"td-alerts/internal/domain"
)

// composed evaluates the rules with Pair or All. They are few, so each walks the ticks
// of its symbols on its own.
type composed struct {
	rules []*composedRule
	byID  map[string]*composedRule
	ticks map[string][]Tick // of the symbols they need
}

type composedRule struct {
	*Rule
	got []*Fire // on the rule's symbol
}

// split separates the rules with Pair or All from the simple ones.
func split(rules []Rule) (simple []Rule, c *composed, err error) {
	c = &composed{byID: map[string]*composedRule{}, ticks: map[string][]Tick{}}
	for i := range rules {
		r := &rules[i]
		if r.Pair == nil && len(r.All) == 0 {
			simple = append(simple, *r)
			continue
		}
		if !r.SeriesFromStart || r.From > 0 || r.Symbol == "*" {
			return nil, nil, fmt.Errorf("rule %s: a rule with a pair or conditions must name its symbol and be there from the start", r.ID)
		}
		rule := &composedRule{Rule: r}
		c.rules = append(c.rules, rule)
		c.byID[r.ID] = rule
		c.ticks[r.Symbol] = nil
		if r.Pair != nil {
			c.ticks[r.Pair.OtherSymbol] = nil
		}
	}
	if len(c.rules) > 0 {
		versions := make(map[string]int, len(rules))
		for i := range rules {
			versions[rules[i].ID]++
		}
		for _, r := range c.rules {
			if versions[r.ID] > 1 {
				return nil, nil, fmt.Errorf("rule %s: updates of a rule with a pair or conditions are not supported", r.ID)
			}
		}
	}
	return simple, c, nil
}

// take reports whether f belongs to one of the rules.
func (c *composed) take(f *Fire) bool {
	r := c.byID[f.RuleID]
	if r == nil || r.Symbol != f.Symbol {
		return false
	}
	r.got = append(r.got, f)
	return true
}

func (c *composed) keep(symbol string, ticks []Tick) {
	if _, needed := c.ticks[symbol]; needed {
		c.ticks[symbol] = ticks
	}
}

func (c *composed) check(r *composedRule) (Report, error) {
	var other []Tick
	if r.Pair != nil && r.Pair.OtherSymbol != r.Symbol {
		other = c.ticks[r.Pair.OtherSymbol]
	}
	fired, err := walk(r.Rule, c.ticks[r.Symbol], other)
	if err != nil {
		return Report{}, fmt.Errorf("rule %s: %w", r.ID, err)
	}
	return compare(r.Symbol, []*slot{fired}, r.got), nil
}

// latest is a series with its latest value.
type latest struct {
	series domain.Series
	value  float64
	has    bool
}

func newLatest(spec domain.SeriesSpec) (*latest, error) {
	series, err := domain.NewSeries(spec)
	return &latest{series: series}, err
}

// update reports whether t gave the series a value.
func (l *latest) update(t *Tick) bool {
	v, ok := l.series.Update(t)
	if ok {
		l.value, l.has = v, true
	}
	return ok
}

// walk goes through the ticks of r's symbol and those of a different other symbol in
// their common order and applies rules 27 to 31 of docs/semantics.md to each.
func walk(r *Rule, ticks, other []Tick) (*slot, error) {
	life := &life{rule: r, until: math.MaxUint64, slot: &slot{ruleID: r.ID}}
	a, err := newLatest(r.Series)
	if err != nil {
		return nil, err
	}
	for i := range r.All {
		condition, err := newLatest(r.All[i].Series)
		if err != nil {
			return nil, err
		}
		life.conditions = append(life.conditions, condition)
	}
	b, onOther := &latest{}, false
	if r.Pair != nil {
		onOther = r.Pair.OtherSymbol != r.Symbol
		if b, err = newLatest(r.Pair.Other); err != nil {
			return nil, err
		}
	}

	deleted := r.Until > 0 || r.OtherUntil > 0
	clock, otherClock := int64(math.MinInt64), int64(math.MinInt64)
	lastN, lastOtherN := uint64(0), uint64(0)
	var above, hasSide bool
	for len(ticks)+len(other) > 0 {
		var t Tick
		var gave bool
		if len(ticks) > 0 && len(other) > 0 && ticks[0].Recv == other[0].Recv {
			return nil, fmt.Errorf("tick %d and tick %d of the other symbol arrived at the same time", ticks[0].N, other[0].N)
		}
		if len(other) == 0 || len(ticks) > 0 && ticks[0].Recv < other[0].Recv {
			t, ticks = ticks[0], ticks[1:]
			if deleted && t.N > r.Until {
				break
			}
			lastN, clock = t.N, max(clock, t.TS)
			t.TS = clock
			gave = a.update(&t)
			for _, c := range life.conditions {
				c.update(&t)
			}
			if r.Pair != nil && !onOther {
				gave = b.update(&t) || gave
			}
		} else {
			t, other = other[0], other[1:]
			if deleted && t.N > r.OtherUntil {
				break
			}
			lastOtherN, otherClock = t.N, max(otherClock, t.TS)
			t.TS = otherClock
			gave = b.update(&t)
		}

		v := a.value
		if r.Pair != nil {
			gave = gave && a.has && b.has
			if r.Pair.Op == domain.Ratio {
				v /= b.value
			} else {
				v -= b.value
			}
		}
		if !gave || math.IsNaN(v) || math.IsInf(v, 0) {
			continue
		}
		now, side := max(clock, otherClock), v >= r.Level
		switch {
		case !hasSide:
			life.baseline(v, t.N, now)
		case side != above:
			life.cross(side, t.N, now)
		}
		above, hasSide = side, true
	}
	if lastN < r.Until || onOther && lastOtherN < r.OtherUntil {
		return nil, fmt.Errorf("deleted after tick %d and tick %d of the other symbol, but these did not come", r.Until, r.OtherUntil)
	}
	return life.slot, nil
}
