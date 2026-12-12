// Package oracle computes which firings a run must have produced and compares
// them with what subscribers received. It is written from docs/semantics.md and
// shares only the series with the engine, never the evaluation of rules.
package oracle

import (
	"cmp"
	"fmt"
	"iter"
	"math"
	"runtime"
	"slices"
	"sort"
	"sync"

	"td-alerts/internal/domain"
)

// Tick is a tick exactly as it was sent: TS, Price and N are always needed,
// DayVolume and Flags by the series that use volumes. Pair rules need Recv: any numbers
// that grow in the order in which the ticks of all symbols arrived.
type Tick = domain.Tick

// Rule is one version of a rule and its life, in tick numbers taken from acks.
// Versions of an updated rule are separate entries with the same ID, the Until
// of one being the From of the next.
type Rule struct {
	domain.Rule

	// From is the tick after which the rule was inserted, 0 = before the first one.
	From uint64
	// FromBySymbol replaces From for a wildcard rule; a missing symbol means 0.
	FromBySymbol map[string]uint64

	// Until is the last tick the rule can fire on, 0 = never deleted. Leave out
	// a rule that was deleted before the first tick of its symbol.
	Until uint64
	// UntilBySymbol replaces Until for a wildcard rule, nil = never deleted. The
	// rule never applies to a symbol that is missing here and in FromBySymbol: it
	// was first seen later. Missing only here is an error.
	UntilBySymbol map[string]uint64
	// OtherUntil is the same as Until for the other symbol of a pair rule. If only one
	// of them is 0, the rule was deleted before the first tick of that symbol.
	OtherUntil uint64

	// SeriesFromStart states that the series has run since the first tick of the
	// symbol. Every rule on a series other than last needs it. Check also needs
	// the rules that kept the series running until this one was inserted. A rule with
	// Pair or All must have been there before the first tick of its symbols.
	SeriesFromStart bool
}

// Policies says which ticks the engine was told to drop: rule 2 in docs/semantics.md.
type Policies struct{ DropStale, DropDuplicates bool }

// Kept returns ticks without those that p drops: the input of Check for such an engine.
func (p Policies) Kept(ticks iter.Seq2[string, []Tick]) iter.Seq2[string, []Tick] {
	if p == (Policies{}) {
		return ticks
	}
	return func(yield func(string, []Tick) bool) {
		for symbol, sent := range ticks {
			if !yield(symbol, p.keep(sent)) {
				return
			}
		}
	}
}

func (p Policies) keep(sent []Tick) []Tick {
	type content struct {
		ts                      int64
		price, bid, ask, volume float64
		flags                   uint8
	}
	kept := make([]Tick, 0, len(sent))
	var now int64
	var previous content
	for _, t := range sent {
		c := content{t.TS, t.Price, t.Bid, t.Ask, t.DayVolume, t.Flags}
		first := len(kept) == 0
		if !first && (p.DropStale && t.TS < now || p.DropDuplicates && c == previous) {
			continue
		}
		if first || t.TS > now {
			now = t.TS
		}
		previous = c
		kept = append(kept, t)
	}
	return kept
}

type Fire struct {
	RuleID, Symbol string
	FireNo, N      uint64
	Up             bool
}

// maxSamples is how many differences of each kind a Report describes.
const maxSamples = 10

// Report compares the received firings with the expected ones. A firing that
// has the right rule, symbol and fire_no but a wrong n or direction counts once,
// as Unexpected.
type Report struct {
	Expected, Got                                  int
	Duplicates, Missing, Unexpected                int
	FirstDuplicates, FirstMissing, FirstUnexpected []string
}

// Clean reports whether every expected firing was received once and nothing else was.
func (r *Report) Clean() bool {
	return r.Duplicates == 0 && r.Missing == 0 && r.Unexpected == 0
}

func (r *Report) add(o *Report) {
	r.Expected += o.Expected
	r.Got += o.Got
	r.Duplicates += o.Duplicates
	r.Missing += o.Missing
	r.Unexpected += o.Unexpected
	r.FirstDuplicates = firstSamples(r.FirstDuplicates, o.FirstDuplicates)
	r.FirstMissing = firstSamples(r.FirstMissing, o.FirstMissing)
	r.FirstUnexpected = firstSamples(r.FirstUnexpected, o.FirstUnexpected)
}

func firstSamples(a, b []string) []string {
	return append(a, b[:min(len(b), maxSamples-len(a))]...)
}

// Check evaluates rules on ticks and compares the result with got, whose order
// does not matter. ticks yields every symbol once, in upper case, with all its
// ticks in arrival order; Check keeps the slices and reads them concurrently.
// An error means that the input does not determine the firings.
func Check(rules []Rule, ticks iter.Seq2[string, []Tick], got []Fire) (Report, error) {
	simple, composed, err := split(rules)
	if err != nil {
		return Report{}, err
	}
	symbolOf := make(map[string]string, len(rules))
	for i := range rules {
		r := &rules[i]
		if r.Series.Kind != domain.KindLast && !r.SeriesFromStart {
			return Report{}, fmt.Errorf("rule %s: the first tick of its series is unknown", r.ID)
		}
		if symbol, ok := symbolOf[r.ID]; ok && symbol != r.Symbol {
			return Report{}, fmt.Errorf("rule %s: an update changes its symbol from %s to %s", r.ID, symbol, r.Symbol)
		}
		symbolOf[r.ID] = r.Symbol
		for symbol, from := range r.FromBySymbol {
			if from > 0 && r.UntilBySymbol != nil && r.UntilBySymbol[symbol] == 0 {
				return Report{}, fmt.Errorf("rule %s was inserted on %s, but its deletion does not name that symbol", r.ID, symbol)
			}
		}
	}
	rulesOn := groupBySymbol(simple)
	gotOn := map[string][]*Fire{}
	for i := range got {
		if !composed.take(&got[i]) {
			gotOn[got[i].Symbol] = append(gotOn[got[i].Symbol], &got[i])
		}
	}

	type result struct {
		report Report
		err    error
	}
	var results []*result
	var workers sync.WaitGroup
	slot := make(chan struct{}, runtime.GOMAXPROCS(0))
	seen := map[string]bool{}
	for symbol, symbolTicks := range ticks {
		if seen[symbol] {
			workers.Wait()
			return Report{}, fmt.Errorf("symbol %s: its ticks came in two parts", symbol)
		}
		seen[symbol] = true
		composed.keep(symbol, symbolTicks)
		res := &result{}
		results = append(results, res)
		slot <- struct{}{}
		workers.Go(func() {
			defer func() { <-slot }()
			slots, err := evaluate(symbol, livesOn(symbol, rulesOn), symbolTicks)
			if err != nil {
				res.err = fmt.Errorf("symbol %s: %w", symbol, err)
				return
			}
			res.report = compare(symbol, slots, gotOn[symbol])
		})
	}
	for _, c := range composed.rules {
		res := &result{}
		results = append(results, res)
		slot <- struct{}{}
		workers.Go(func() {
			defer func() { <-slot }()
			res.report, res.err = composed.check(c)
		})
	}
	workers.Wait()

	var total Report
	for _, res := range results {
		if res.err != nil {
			return Report{}, res.err
		}
		total.add(&res.report)
	}
	for i := range rules {
		if symbol, ok := namesUnseen(&rules[i], seen); ok {
			return Report{}, fmt.Errorf("the life of rule %s names a tick of %s, which has no ticks", rules[i].ID, symbol)
		}
	}
	for symbol, fires := range gotOn {
		if !seen[symbol] {
			report := compare(symbol, nil, fires)
			total.add(&report)
		}
	}
	return total, nil
}

// namesUnseen looks for a symbol without ticks that has a tick number in r.
func namesUnseen(r *Rule, seen map[string]bool) (symbol string, ok bool) {
	if r.Symbol != "*" {
		return r.Symbol, (r.From > 0 || r.Until > 0) && !seen[r.Symbol]
	}
	for _, ns := range []map[string]uint64{r.FromBySymbol, r.UntilBySymbol} {
		for symbol, n := range ns {
			if n > 0 && !seen[symbol] {
				return symbol, true
			}
		}
	}
	return "", false
}

// life is one version of a rule on one symbol.
type life struct {
	rule        *Rule
	from, until uint64
	slot        *slot
	fired       bool
	firedAt     int64 // symbol clock of the latest firing
	conditions  []*latest
}

// slot is a (rule ID, symbol) pair; fire_no is the position in events plus 1.
type slot struct {
	ruleID string
	events []event
	last   *life // the latest version so far
}

type event struct {
	n        uint64
	up, seen bool
}

// groupBySymbol keeps the order of the rules of a symbol; wildcards are under "*".
func groupBySymbol(rules []Rule) map[string][]*Rule {
	groups := map[string][]*Rule{}
	for i := range rules {
		groups[rules[i].Symbol] = append(groups[rules[i].Symbol], &rules[i])
	}
	return groups
}

// livesOn returns the rules that apply to symbol in order of insertion.
func livesOn(symbol string, rulesOn map[string][]*Rule) []*life {
	rules := slices.Concat(rulesOn[symbol], rulesOn["*"])
	lives := make([]*life, 0, len(rules))
	for _, r := range rules {
		l := &life{rule: r, from: r.From, until: r.Until}
		if r.Symbol == "*" {
			l.from, l.until = r.FromBySymbol[symbol], r.UntilBySymbol[symbol]
			if r.UntilBySymbol != nil && l.until == 0 {
				continue
			}
		}
		if l.until == 0 {
			l.until = math.MaxUint64
		}
		lives = append(lives, l)
	}
	slices.SortStableFunc(lives, func(a, b *life) int { return cmp.Compare(a.from, b.from) })
	return lives
}

// seriesRules is a series with the rules on it. All of them see the same values,
// so the side a rule was on before a tick follows from the previous value.
type seriesRules struct {
	series    domain.Series
	runsUntil uint64  // the last tick with a live rule, among the rules added so far
	value     float64 // the latest one, if hasValue
	hasValue  bool
	byLevel   []*life // including those not inserted yet and those deleted
	waiting   []*life // inserted before the first value
}

// evaluate returns the firings of every slot of symbol.
func evaluate(symbol string, lives []*life, ticks []Tick) ([]*slot, error) {
	slots, err := linkVersions(lives)
	if err != nil {
		return nil, err
	}
	bySpec := map[domain.SeriesSpec]*seriesRules{}
	var all []*seriesRules
	for _, l := range lives {
		s := bySpec[l.rule.Series]
		if s == nil {
			series, err := domain.NewSeries(l.rule.Series)
			if err != nil {
				return nil, err
			}
			s = &seriesRules{series: series}
			bySpec[l.rule.Series] = s
			all = append(all, s)
		}
		if l.rule.Series.Kind != domain.KindLast && l.from > s.runsUntil {
			return nil, fmt.Errorf("rule %s was inserted after tick %d, when no rule had kept its series running", l.rule.ID, l.from)
		}
		s.runsUntil = max(s.runsUntil, l.until)
		s.byLevel = append(s.byLevel, l)
	}
	for _, s := range all {
		slices.SortFunc(s.byLevel, func(a, b *life) int { return cmp.Compare(a.rule.Level, b.rule.Level) })
	}

	toInsert := lives
	insert := func(n uint64, now int64) {
		for len(toInsert) > 0 && toInsert[0].from == n {
			l := toInsert[0]
			toInsert = toInsert[1:]
			if s := bySpec[l.rule.Series]; s.hasValue {
				l.baseline(s.value, n, now)
			} else {
				s.waiting = append(s.waiting, l)
			}
		}
	}
	insert(0, 0)
	lastN, now := uint64(0), int64(math.MinInt64)
	var t Tick
	for i := range ticks {
		t = ticks[i]
		if t.N <= lastN {
			return nil, fmt.Errorf("tick %d follows tick %d", t.N, lastN)
		}
		lastN, now = t.N, max(now, t.TS)
		t.TS = now
		for _, s := range all {
			if v, ok := s.series.Update(&t); ok {
				s.next(v, t.N, now)
			}
		}
		insert(t.N, now)
		if len(toInsert) > 0 && toInsert[0].from < t.N {
			break
		}
	}
	if len(toInsert) > 0 {
		l := toInsert[0]
		return nil, fmt.Errorf("rule %s was inserted after tick %d, which %s does not have", l.rule.ID, l.from, symbol)
	}
	for _, l := range lives {
		if l.until != math.MaxUint64 && l.until > lastN {
			return nil, fmt.Errorf("rule %s was deleted after tick %d, but %s ends at tick %d", l.rule.ID, l.until, symbol, lastN)
		}
	}
	return slots, nil
}

// linkVersions gives the versions of one rule a common slot.
func linkVersions(lives []*life) ([]*slot, error) {
	byID := make(map[string]*slot, len(lives))
	slots := make([]*slot, 0, len(lives))
	for _, l := range lives {
		if l.until < l.from {
			return nil, fmt.Errorf("rule %s was deleted before it was inserted", l.rule.ID)
		}
		s := byID[l.rule.ID]
		if s == nil {
			s = &slot{ruleID: l.rule.ID}
			byID[l.rule.ID] = s
			slots = append(slots, s)
		} else if s.last.until != l.from {
			return nil, fmt.Errorf("rule %s: the version inserted after tick %d does not continue the one before it", l.rule.ID, l.from)
		}
		l.slot, s.last = s, l
	}
	return slots, nil
}

// next moves the series to value v on tick n.
func (s *seriesRules) next(v float64, n uint64, now int64) {
	old, had := s.value, s.hasValue
	s.value, s.hasValue = v, true
	if !had {
		for _, l := range s.waiting {
			l.baseline(v, n, now)
		}
		s.waiting = nil
		return
	}
	if v == old {
		return
	}
	// side(x) is x >= L, so the side differs exactly for lower < L <= upper.
	lower, upper, up := min(old, v), max(old, v), v > old
	first := sort.Search(len(s.byLevel), func(i int) bool { return s.byLevel[i].rule.Level > lower })
	for _, l := range s.byLevel[first:] {
		if l.rule.Level > upper {
			break
		}
		if l.from < n {
			l.cross(up, n, now)
		}
	}
}

func (l *life) baseline(v float64, n uint64, now int64) {
	above := v >= l.rule.Level
	if l.rule.Mode == domain.IsAbove && above || l.rule.Mode == domain.IsBelow && !above {
		l.fire(above, n, now)
	}
}

func (l *life) cross(up bool, n uint64, now int64) {
	switch l.rule.Mode {
	case domain.CrossAny:
		l.fire(up, n, now)
	case domain.CrossUp, domain.IsAbove:
		if up {
			l.fire(up, n, now)
		}
	case domain.CrossDown, domain.IsBelow:
		if !up {
			l.fire(up, n, now)
		}
	}
}

// fire records a firing unless the rule is deleted, spent or cooling down or a condition
// does not hold.
func (l *life) fire(up bool, n uint64, now int64) {
	if n > l.until {
		return
	}
	for i, c := range l.conditions {
		if want := &l.rule.All[i]; !c.has || (c.value >= want.Level) != want.Above {
			return
		}
	}
	if l.fired && l.rule.Rearm == domain.Once {
		return
	}
	if l.fired && l.rule.Rearm == domain.Cooldown && now-l.firedAt < l.rule.Cooldown {
		return
	}
	l.fired, l.firedAt = true, now
	l.slot.events = append(l.slot.events, event{n: n, up: up})
}

// compare marks the events of slots that are in got.
func compare(symbol string, slots []*slot, got []*Fire) Report {
	report := Report{Got: len(got)}
	byID := make(map[string]*slot, len(slots))
	for _, s := range slots {
		byID[s.ruleID] = s
		report.Expected += len(s.events)
	}
	for _, f := range got {
		s := byID[f.RuleID]
		if s == nil || f.FireNo == 0 || f.FireNo > uint64(len(s.events)) {
			report.Unexpected++
			sample(&report.FirstUnexpected, f)
			continue
		}
		e := &s.events[f.FireNo-1]
		switch {
		case e.seen:
			report.Duplicates++
			sample(&report.FirstDuplicates, f)
		case e.n != f.N || e.up != f.Up:
			report.Unexpected++
			if len(report.FirstUnexpected) < maxSamples {
				want := Fire{f.RuleID, symbol, f.FireNo, e.n, e.up}
				report.FirstUnexpected = append(report.FirstUnexpected, fmt.Sprintf("%s, want %s", f, &want))
			}
		}
		e.seen = true
	}
	for _, s := range slots {
		for i := range s.events {
			if e := &s.events[i]; !e.seen {
				report.Missing++
				sample(&report.FirstMissing, &Fire{s.ruleID, symbol, uint64(i + 1), e.n, e.up})
			}
		}
	}
	return report
}

func sample(to *[]string, f *Fire) {
	if len(*to) < maxSamples {
		*to = append(*to, f.String())
	}
}

func (f *Fire) String() string {
	dir := "down"
	if f.Up {
		dir = "up"
	}
	return fmt.Sprintf("rule %s on %s: fire_no %d %s at n=%d", f.RuleID, f.Symbol, f.FireNo, dir, f.N)
}
