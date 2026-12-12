package service_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// The reference evaluator recomputes everything from scratch on every tick: the
// candles of every interval from all ticks of the symbol, and every indicator
// from a fresh instance fed with all closed candles. It follows the design text
// for warm-up directly: each (rule, symbol) remembers its last complete step and
// whether it is in warm-up.
type reference struct {
	t       testing.TB
	parser  *condition.Parser
	ticks   map[string][]domain.Tick
	prev    map[string]condition.Frame
	rules   []*refRule
	warming map[[2]string]bool
	alerts  []string
}

type refRule struct {
	def   rules.Rule
	cond  *condition.Condition
	keys  []condition.OperandKey
	descs map[condition.OperandKey]condition.Operand
	live  bool
	pairs map[string]*refPair
}

type refPair struct {
	active       bool
	inWarmup     bool
	lastComplete condition.Frame
}

func newReference(t testing.TB, parser *condition.Parser) *reference {
	return &reference{t: t, parser: parser, ticks: map[string][]domain.Tick{}, prev: map[string]condition.Frame{}, warming: map[[2]string]bool{}}
}

// define registers a rule that is created later; the reference computes the
// operands of every defined rule on every tick, so a rule created mid-stream
// finds its operands on the previous tick.
func (r *reference) define(def rules.Rule) *refRule {
	cond, err := r.parser.Parse(def.Condition)
	if err != nil {
		r.t.Fatalf("parse %s: %v", def.Condition, err)
	}
	rr := &refRule{def: def, cond: cond, keys: cond.Operands(), descs: map[condition.OperandKey]condition.Operand{}, pairs: map[string]*refPair{}}
	for _, k := range rr.keys {
		d, err := r.parser.ParseKey(k)
		if err != nil {
			r.t.Fatal(err)
		}
		rr.descs[k] = d
	}
	r.rules = append(r.rules, rr)
	return rr
}

func (r *reference) create(rr *refRule) {
	rr.live = true
	for _, s := range rr.def.Symbols {
		p := &refPair{}
		if prev := r.prev[s]; prev != nil && completeFor(rr.keys, prev) {
			p.lastComplete = restrictTo(rr.keys, prev)
		}
		rr.pairs[s] = p
	}
}

func (r *reference) forget(symbol string) {
	r.prev[symbol] = nil
	for _, rr := range r.rules {
		if p, ok := rr.pairs[symbol]; ok && rr.live && !p.inWarmup {
			p.lastComplete = nil
		}
	}
}

func (r *reference) tick(t domain.Tick) {
	r.ticks[t.Symbol] = append(r.ticks[t.Symbol], t)
	cur := r.frame(t.Symbol)
	for _, rr := range r.rules {
		p, ok := rr.pairs[t.Symbol]
		if !rr.live || !ok {
			continue
		}
		complete := completeFor(rr.keys, cur)
		prev := r.prev[t.Symbol]
		if (!complete || p.inWarmup) && p.lastComplete != nil {
			prev = p.lastComplete
		}
		switch rr.cond.Eval(prev, cur) {
		case condition.True:
			if !p.active {
				p.active = true
				r.alerts = append(r.alerts, alertLine(rr.def.ID, t, rr.keys, cur))
			}
		case condition.False:
			p.active = false
		}
		p.inWarmup = !complete
		if complete {
			p.lastComplete = restrictTo(rr.keys, cur)
		}
	}
	r.prev[t.Symbol] = cur
}

// held is what the engine must report as held for the pair.
func (p *refPair) held() condition.Frame {
	if p.inWarmup {
		return p.lastComplete
	}
	return nil
}

func (r *reference) frame(symbol string) condition.Frame {
	ticks := r.ticks[symbol]
	f := condition.Frame{"price": condition.Of(ticks[len(ticks)-1].Price)}
	bars := map[string][]indicator.Bar{}
	for _, rr := range r.rules {
		if !slices.Contains(rr.def.Symbols, symbol) {
			continue
		}
		for _, k := range rr.keys {
			d := rr.descs[k]
			if d.Kind != condition.KindIndicator {
				continue
			}
			if _, done := f[k]; done {
				continue
			}
			if r.warming[[2]string{symbol, d.Indicator.Interval}] {
				f[k] = condition.Value{}
				continue
			}
			b, ok := bars[d.Indicator.Interval]
			if !ok {
				b = closedBars(ticks, d.Indicator.Interval)
				bars[d.Indicator.Interval] = b
			}
			ind, err := indicator.New(d.Indicator.Name, d.Indicator.Params)
			if err != nil {
				r.t.Fatal(err)
			}
			for _, bar := range b {
				ind.Update(bar)
			}
			if v, ok := ind.Value(d.Indicator.Output); ok {
				f[k] = condition.Of(v)
			} else {
				f[k] = condition.None()
			}
		}
	}
	return f
}

// closedBars builds the candles of an interval from all ticks; the last one is
// still open and left out.
func closedBars(ticks []domain.Tick, interval string) []indicator.Bar {
	dur := map[string]time.Duration{"1min": time.Minute, "5min": 5 * time.Minute, "1h": time.Hour}[interval]
	var out []indicator.Bar
	for _, t := range ticks {
		start := t.TS.UTC().Truncate(dur)
		if n := len(out); n > 0 && out[n-1].Start.Equal(start) {
			b := &out[n-1]
			b.High, b.Low, b.Close = math.Max(b.High, t.Price), math.Min(b.Low, t.Price), t.Price
			continue
		}
		out = append(out, indicator.Bar{Start: start, Open: t.Price, High: t.Price, Low: t.Price, Close: t.Price})
	}
	if len(out) > 0 {
		out = out[:len(out)-1]
	}
	return out
}

func completeFor(keys []condition.OperandKey, f condition.Frame) bool {
	for _, k := range keys {
		if f[k].State == condition.Unknown {
			return false
		}
	}
	return true
}

func restrictTo(keys []condition.OperandKey, f condition.Frame) condition.Frame {
	out := condition.Frame{}
	for _, k := range keys {
		out[k] = f[k]
	}
	return out
}

func alertLine(ruleID string, t domain.Tick, keys []condition.OperandKey, cur condition.Frame) string {
	var vals []string
	for _, k := range keys {
		if v := cur[k]; v.State == condition.Present {
			vals = append(vals, fmt.Sprintf("%s=%v", k, v.Number))
		}
	}
	vals = append(vals, fmt.Sprintf("%s=%v", service.ReceivedAtKey, float64(t.ReceivedAt.UnixMilli())))
	sort.Strings(vals)
	return fmt.Sprintf("%s@%s %s {%s}", ruleID, t.Symbol, t.TS.Format(time.RFC3339Nano), strings.Join(vals, " "))
}

func engineLines(step domain.Step) []string {
	var out []string
	for _, a := range step.Alerts {
		var vals []string
		for k, v := range a.Values {
			vals = append(vals, fmt.Sprintf("%s=%v", k, v))
		}
		sort.Strings(vals)
		out = append(out, fmt.Sprintf("%s@%s %s {%s}", a.RuleID, a.Symbol, a.TriggeredAt.Format(time.RFC3339Nano), strings.Join(vals, " ")))
	}
	return out
}

// gen builds random conditions over price and the six indicators on 1min, 5min
// and 1h, with operands drawn from groups of comparable scale.
type gen struct{ rnd *rand.Rand }

func (g gen) interval() string { return []string{"1min", "5min", "1h"}[g.rnd.IntN(3)] }

func (g gen) period(lo, hi int) int { return lo + g.rnd.IntN(hi-lo+1) }

func (g gen) priceLike() string {
	switch g.rnd.IntN(6) {
	case 0, 1:
		return price
	case 2:
		return sma(g.interval(), g.period(2, 5))
	case 3:
		return fmt.Sprintf(`{"indicator":{"name":"ema","interval":%q,"time_period":%d}}`, g.interval(), g.period(2, 5))
	case 4:
		out := []string{"upper_band", "middle_band", "lower_band"}[g.rnd.IntN(3)]
		return fmt.Sprintf(`{"indicator":{"name":"bbands","interval":%q,"time_period":%d,"output":%q}}`, g.interval(), g.period(2, 5), out)
	}
	return val(math.Round((100+g.rnd.Float64()*4-2)*100) / 100)
}

func (g gen) small() string {
	switch g.rnd.IntN(3) {
	case 0:
		return fmt.Sprintf(`{"indicator":{"name":"roc","interval":%q,"time_period":%d}}`, g.interval(), g.period(1, 4))
	case 1:
		out := []string{"macd", "macd_signal", "macd_hist"}[g.rnd.IntN(3)]
		return fmt.Sprintf(`{"indicator":{"name":"macd","interval":%q,"fast_period":2,"slow_period":%d,"signal_period":%d,"output":%q}}`,
			g.interval(), g.period(3, 6), g.period(2, 3), out)
	}
	return val(math.Round((g.rnd.Float64()-0.5)*100) / 100)
}

func (g gen) comparison() string {
	op := []string{"gt", "gte", "lt", "lte", "crosses_above", "crosses_below"}[g.rnd.IntN(6)]
	switch g.rnd.IntN(4) {
	case 0:
		rsi := fmt.Sprintf(`{"indicator":{"name":"rsi","interval":%q,"time_period":%d}}`, g.interval(), g.period(2, 5))
		return cmp(rsi, op, val(float64(30+g.rnd.IntN(41))))
	case 1:
		return cmp(g.small(), op, g.small())
	}
	return cmp(g.priceLike(), op, g.priceLike())
}

func (g gen) condition(depth int) string {
	if depth == 0 || g.rnd.IntN(3) == 0 {
		return g.comparison()
	}
	kind := []string{"all", "any"}[g.rnd.IntN(2)]
	n := 1 + g.rnd.IntN(3)
	parts := make([]string, n)
	for i := range parts {
		parts[i] = g.condition(depth - 1)
	}
	return fmt.Sprintf(`{%q:[%s]}`, kind, strings.Join(parts, ","))
}

// TestEngineMatchesReference drives the engine and the reference with random
// rules (created and deleted mid-stream), batches of ticks with equal
// timestamps and gaps, warm-up windows and forgotten symbols, and requires
// identical alerts and, after every batch, identical active flags and held steps.
func TestEngineMatchesReference(t *testing.T) {
	seeds := 12
	if testing.Short() {
		seeds = 3
	}
	total := 0
	for seed := range seeds {
		total += runReference(t, uint64(seed))
	}
	if total < 50 {
		t.Fatalf("only %d alerts over all seeds: the test checks too little", total)
	}
}

func runReference(t *testing.T, seed uint64) int {
	rnd := rand.New(rand.NewPCG(seed, 7))
	g := gen{rnd}
	parser := newParser(t)
	e := newEngine(t, service.DefaultConfig())
	ref := newReference(t, parser)
	symbols := []string{"EVAL:A", "EVAL:B", "EVAL:C"}

	var defs []*refRule
	for i := range 10 {
		var syms []string
		for _, s := range symbols {
			if rnd.IntN(2) == 0 {
				syms = append(syms, s)
			}
		}
		if len(syms) == 0 {
			syms = symbols[:1]
		}
		def := streamRule(fmt.Sprintf("r%d", i), g.condition(3), syms...)
		defs = append(defs, ref.define(def))
	}

	ts := map[string]time.Time{}
	px := map[string]float64{}
	for _, s := range symbols {
		ts[s], px[s] = t0, 100
	}
	nextTick := func(s string) domain.Tick {
		switch r := rnd.IntN(100); {
		case r < 15:
		case r < 85:
			ts[s] = ts[s].Add(time.Duration(1+rnd.IntN(30)) * time.Second)
		case r < 98:
			ts[s] = ts[s].Add(time.Duration(2+rnd.IntN(18)) * time.Minute)
		default:
			ts[s] = ts[s].Add(time.Duration(1+rnd.IntN(3)) * time.Hour)
		}
		px[s] = math.Round((px[s]+rnd.NormFloat64()*0.3)*100) / 100
		return domain.Tick{Symbol: s, Price: px[s], TS: ts[s], ReceivedAt: ts[s].Add(time.Duration(rnd.IntN(900)) * time.Millisecond)}
	}

	var got, want []string
	states := map[[2]string]rules.RuleState{}
	held := 0
	created := 0
	for step := range 700 {
		switch r := rnd.IntN(100); {
		case r < 3 && created < len(defs):
			// Rules appear over the first part of the stream.
			create(t, e, defs[created].def)
			ref.create(defs[created])
			created++
		case r < 4:
			if rr := defs[rnd.IntN(len(defs))]; rr.live {
				remove(t, e, rr.def.ID)
				rr.live = false
				for k := range states {
					if k[0] == rr.def.ID {
						delete(states, k)
					}
				}
			}
		case r < 5:
			s := symbols[rnd.IntN(3)]
			stepF := e.Forget([]string{s})
			if !slices.Contains(stepF.Forget, s) {
				t.Fatalf("seed %d: forget step %+v", seed, stepF)
			}
			ref.forget(s)
		}
		if step < 30 && created == 0 {
			create(t, e, defs[0].def)
			ref.create(defs[0])
			created++
		}

		// A warm-up toggle on a symbol is followed at once by a tick of that
		// symbol, so the flags at a rule's creation are those of the last tick.
		first := symbols[rnd.IntN(3)]
		if rnd.IntN(12) == 0 {
			k := [2]string{first, g.interval()}
			on := !ref.warming[k]
			e.SetWarming(k[0], k[1], on)
			if on {
				ref.warming[k] = true
			} else {
				delete(ref.warming, k)
			}
		}
		batch := []domain.Tick{nextTick(first)}
		for range rnd.IntN(4) {
			batch = append(batch, nextTick(symbols[rnd.IntN(3)]))
		}
		out := apply(t, e, batch...)
		for _, tick := range batch {
			ref.tick(tick)
		}
		got = append(got, engineLines(out)...)
		checkStates(t, seed, step, out, ref, states)
		for _, st := range out.RuleStates {
			if st.Held != nil {
				held++
			}
		}
	}
	want = ref.alerts
	if !slices.Equal(got, want) {
		t.Fatalf("seed %d: %s", seed, firstDiff(got, want))
	}
	t.Logf("seed %d: %d alerts, %d held steps written", seed, len(got), held)
	return len(got)
}

// checkStates folds the step's rule states (the engine reports changes only)
// into states and compares every live pair with the reference: active flag and
// held step.
func checkStates(t *testing.T, seed uint64, step int, out domain.Step, ref *reference, states map[[2]string]rules.RuleState) {
	t.Helper()
	for _, st := range out.RuleStates {
		states[[2]string{st.RuleID, st.Symbol}] = st
	}
	for _, rr := range ref.rules {
		if !rr.live {
			continue
		}
		for s, p := range rr.pairs {
			st := states[[2]string{rr.def.ID, s}]
			if st.Active != p.active || (st.Held == nil) != (p.held() == nil) || !equalFrames(st.Held, p.held()) {
				t.Fatalf("seed %d step %d: %s@%s engine active %v held %v, reference active %v held %v",
					seed, step, rr.def.ID, s, st.Active, st.Held, p.active, p.held())
			}
		}
	}
}
