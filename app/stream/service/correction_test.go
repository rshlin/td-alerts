package service_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// lt is a live tick stamped with minute m (as the feed stamps it) and received
// sec seconds into that minute.
func lt(m int, sec float64, price float64) domain.Tick {
	ts := t0.Add(time.Duration(m) * time.Minute)
	return domain.Tick{Symbol: live, Price: price, TS: ts, ReceivedAt: ts.Add(time.Duration(sec * float64(time.Second)))}
}

func indicatorOp(name, interval string, period int) string {
	return fmt.Sprintf(`{"indicator":{"name":%q,"interval":%q,"time_period":%d}}`, name, interval, period)
}

// warmLive creates the rules and clears warm-up of the live pairs they use.
func warmLive(t testing.TB, e *service.Engine, defs ...rules.Rule) {
	t.Helper()
	for _, r := range defs {
		create(t, e, r)
	}
	for _, iv := range domain.Intervals() {
		e.SetWarming(live, iv.Name, false)
	}
}

func TestLiveAlertTimeIsArrival(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	warmLive(t, e, streamRule("r1", cmp(price, "gt", val(100)), live))
	tick := lt(3, 41.5, 101)
	step := apply(t, e, tick)
	if len(step.Alerts) != 1 {
		t.Fatalf("alerts %+v", step.Alerts)
	}
	a := step.Alerts[0]
	if !a.TriggeredAt.Equal(tick.ReceivedAt) || a.Values[service.FeedTimeKey] != float64(tick.TS.UnixMilli()) {
		t.Fatalf("triggered_at %v feed_time %v, want arrival %v and feed minute %v",
			a.TriggeredAt, a.Values[service.FeedTimeKey], tick.ReceivedAt, tick.TS)
	}
	if _, ok := a.Values["received_at"]; ok {
		t.Fatalf("values still carry received_at: %v", a.Values)
	}
	// EVAL: keeps the tick time (TestAlertFields checks the fields in full).
	create(t, e, streamRule("r2", cmp(price, "gt", val(100)), sym))
	ev := tk(sym, 5, 101)
	if step := apply(t, e, ev); len(step.Alerts) != 1 || !step.Alerts[0].TriggeredAt.Equal(ev.TS) {
		t.Fatalf("eval alerts %+v, want triggered_at %v", step.Alerts, ev.TS)
	}
}

func TestCorrectionRecomputesIndicatorsFromCorrectedCandles(t *testing.T) {
	sma1, rsi1, sma5 := indicatorOp("sma", "1min", 3), indicatorOp("rsi", "1min", 4), indicatorOp("sma", "5min", 2)
	e := newEngine(t, service.DefaultConfig())
	// The tracking rule never fires: it only keeps the indicators attached.
	warmLive(t, e, streamRule("track", `{"all":[`+cmp(sma1, "lt", val(-1))+`,`+cmp(rsi1, "lt", val(-1))+`,`+cmp(sma5, "lt", val(-1))+`]}`, live))
	rnd := rand.New(rand.NewPCG(4, 4))
	var ticks []domain.Tick
	for m := range 15 {
		for i := range 2 {
			ticks = append(ticks, lt(m, float64(10+20*i), math.Round(100+rnd.NormFloat64()*300)/100))
		}
	}
	apply(t, e, ticks...)
	// 15:09 ends the 5min candle of 15:05, so both series are corrected.
	corr := lt(9, 59, 80)
	step := apply(t, e, corr)
	if len(step.Alerts) != 0 || len(step.RuleStates) != 0 || len(step.Symbols) != 0 || len(step.Bars) != 2 {
		t.Fatalf("correction step %+v, want only the two corrected candles", step)
	}

	b1, b5 := closedBars(ticks, "1min"), closedBars(ticks, "5min")
	for _, b := range []*indicator.Bar{&b1[9], &b5[1]} {
		b.Close, b.High, b.Low = 80, max(b.High, 80), min(b.Low, 80)
	}
	if step.Bars[0].Bar != b1[9] || step.Bars[1].Bar != b5[1] {
		t.Fatalf("corrected bars %+v, want %+v and %+v", step.Bars, b1[9], b5[1])
	}
	want := map[string]float64{}
	for _, c := range []struct {
		prefix, name string
		bars         []indicator.Bar
		period       int
	}{{"sma(1min", "sma", b1, 3}, {"rsi(1min", "rsi", b1, 4}, {"sma(5min", "sma", b5, 2}} {
		ind, err := indicator.New(c.name, map[string]any{"time_period": float64(c.period)})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range c.bars {
			ind.Update(b)
		}
		v, ok := ind.Value(indicator.DefaultOutput(c.name))
		if !ok {
			t.Fatalf("%s has no value", c.prefix)
		}
		want[c.prefix] = v
	}

	// A probe created now fires on the next tick (same minute: nothing closes)
	// and shows the indicators that tick sees.
	create(t, e, streamRule("probe", `{"all":[`+cmp(sma1, "gt", val(-1))+`,`+cmp(rsi1, "gt", val(-1))+`,`+cmp(sma5, "gt", val(-1))+`]}`, live))
	next := apply(t, e, lt(14, 50, 1))
	if len(next.Alerts) != 1 {
		t.Fatalf("probe alerts %+v", next.Alerts)
	}
	for k, v := range next.Alerts[0].Values {
		for prefix, w := range want {
			if !strings.HasPrefix(string(k), prefix) {
				continue
			}
			if v != w {
				t.Errorf("%s = %v after the correction, want %v from scratch", k, v, w)
			}
			delete(want, prefix)
		}
	}
	if len(want) != 0 {
		t.Fatalf("probe values %v miss %v", next.Alerts[0].Values, want)
	}
}

func TestCorrectionNeverFiresByItself(t *testing.T) {
	sma2 := indicatorOp("sma", "1min", 2)
	e := newEngine(t, service.DefaultConfig())
	warmLive(t, e,
		streamRule("cross", cmp(sma2, "crosses_above", val(105)), live),
		streamRule("over", cmp(sma2, "gt", val(105)), live))
	// Closed 1min candles at 100 and 100: sma 100.
	step := apply(t, e, lt(0, 5, 100), lt(1, 5, 100), lt(2, 5, 100))
	if len(step.Alerts) != 0 {
		t.Fatalf("alerts before the correction %+v", step.Alerts)
	}
	// Minute 1 closes at 120 after all: sma 110, above 105.
	step = apply(t, e, lt(1, 59, 120))
	if len(step.Alerts) != 0 || len(step.RuleStates) != 0 || len(step.Symbols) != 0 {
		t.Fatalf("correction step %+v, want no alert, state or last tick", step)
	}
	if len(step.Bars) != 1 || step.Bars[0].Bar.Close != 120 || step.Bars[0].Bar.High != 120 {
		t.Fatalf("correction bars %+v", step.Bars)
	}
	// The next tick sees sma 110: the comparison fires, the crossing does not,
	// because the previous step's sma was corrected too.
	if got := fired(apply(t, e, lt(2, 30, 100))); !slices.Equal(got, []string{"over@" + live}) {
		t.Fatalf("fired %v, want only over", got)
	}
}

func TestIgnoredCorrectionIsCounted(t *testing.T) {
	ignored := 0
	e := service.New(service.DefaultConfig(), newParser(t), service.Deps{CorrectionIgnored: func() { ignored++ }})
	const other = "ETH/USD"
	warmLive(t, e,
		streamRule("sma", cmp(indicatorOp("sma", "1min", 2), "gt", val(1)), live),
		streamRule("price", cmp(price, "gt", val(1)), other))
	apply(t, e, lt(5, 1, 100), lt(6, 1, 100), lt(7, 1, 100))
	o := lt(7, 1, 100)
	o.Symbol = other
	apply(t, e, o)

	old := o
	old.TS = t0.Add(6 * time.Minute)
	for _, c := range []domain.Tick{
		lt(2, 1, 50), // before the first kept candle
		old,          // ETH/USD tracks no interval
	} {
		if step := apply(t, e, c); len(step.Bars) != 0 || len(step.Symbols) != 0 {
			t.Fatalf("ignored correction wrote %+v", step)
		}
	}
	if ignored != 2 {
		t.Fatalf("ignored %d, want 2", ignored)
	}
	// An applied correction is not counted.
	if step := apply(t, e, lt(5, 59, 90)); len(step.Bars) != 1 || ignored != 2 {
		t.Fatalf("bars %+v ignored %d", step.Bars, ignored)
	}
}

// storeFold folds Steps the way the store does (Evict, upserts, Forget) and
// gives the snapshot Store.Load would return.
type storeFold struct {
	states  map[[2]string]rules.RuleState
	symbols map[string]domain.SymbolState
	bars    map[string]domain.Candle
}

func newStoreFold() *storeFold {
	return &storeFold{states: map[[2]string]rules.RuleState{}, symbols: map[string]domain.SymbolState{}, bars: map[string]domain.Candle{}}
}

func (f *storeFold) add(step domain.Step) {
	for _, n := range step.Evict {
		delete(f.symbols, n)
		for k, c := range f.bars {
			if c.Symbol == n {
				delete(f.bars, k)
			}
		}
	}
	for _, st := range step.RuleStates {
		f.states[[2]string{st.RuleID, st.Symbol}] = st
	}
	for _, s := range step.Symbols {
		f.symbols[s.Symbol] = s
	}
	for _, c := range step.Bars {
		f.bars[fmt.Sprintf("%s %s %d", c.Symbol, c.Interval, c.Bar.Start.UnixNano())] = c
	}
	for _, n := range step.Forget {
		delete(f.symbols, n)
	}
}

func (f *storeFold) snapshot(defs []rules.Rule) service.Snapshot {
	snap := service.Snapshot{Rules: defs}
	for _, st := range f.states {
		snap.States = append(snap.States, st)
	}
	for _, s := range f.symbols {
		snap.Symbols = append(snap.Symbols, s)
	}
	for _, c := range f.bars {
		snap.Bars = append(snap.Bars, c)
	}
	// Ordered by symbol, interval and start, as Store.Load reads them.
	slices.SortFunc(snap.Bars, func(a, b domain.Candle) int {
		if c := strings.Compare(a.Symbol, b.Symbol); c != 0 {
			return c
		}
		if c := strings.Compare(a.Interval, b.Interval); c != 0 {
			return c
		}
		return a.Bar.Start.Compare(b.Bar.Start)
	})
	return snap
}

// TestRestoreAfterCorrectionsEqualsUninterrupted runs a live stream with
// corrections, stops it (once right after a correction), restores a new engine
// from the folded Steps and requires the same alerts afterwards as an engine
// that never stopped.
func TestRestoreAfterCorrectionsEqualsUninterrupted(t *testing.T) {
	sma1, rsi1, ema5, sma5 := indicatorOp("sma", "1min", 3), indicatorOp("rsi", "1min", 4), indicatorOp("ema", "5min", 3), indicatorOp("sma", "5min", 2)
	defs := []rules.Rule{
		streamRule("over-sma", cmp(price, "gt", sma1), live),
		streamRule("rsi-low", cmp(rsi1, "lt", val(40)), live),
		streamRule("price-up", cmp(price, "crosses_above", val(100)), live),
		streamRule("ema-under", cmp(ema5, "lt", price), live),
		streamRule("sma-over", `{"any":[`+cmp(sma1, "gt", sma5)+`,`+cmp(rsi1, "gt", val(70))+`]}`, live),
	}
	for seed := range uint64(6) {
		rnd := rand.New(rand.NewPCG(seed, 9))
		split := 700 + rnd.IntN(300)
		var events []domain.Tick
		m, px, corrections := 0, 100.0, 0
		for i := range 1500 {
			// Even seeds stop right after a correction.
			if (rnd.IntN(6) == 0 || (seed%2 == 0 && i == split-1)) && m > 1 {
				back := 1 + rnd.IntN(min(m, 12))
				events = append(events, lt(m-back, 59, math.Round((px+rnd.NormFloat64())*100)/100))
				corrections++
				continue
			}
			if rnd.IntN(3) == 0 {
				m++
			}
			px = math.Round((px+rnd.NormFloat64()*0.4)*100) / 100
			events = append(events, lt(m, float64(rnd.IntN(60)), px))
		}

		run := func(e *service.Engine, from, to int, f *storeFold) []string {
			var lines []string
			for _, ev := range events[from:to] {
				step := apply(t, e, ev)
				lines = append(lines, engineLines(step)...)
				if f != nil {
					f.add(step)
				}
			}
			return lines
		}
		whole, first := newEngine(t, service.DefaultConfig()), newEngine(t, service.DefaultConfig())
		warmLive(t, whole, defs...)
		warmLive(t, first, defs...)
		run(whole, 0, split, nil)
		want := run(whole, split, len(events), nil)

		f := newStoreFold()
		run(first, 0, split, f)
		restored := newEngine(t, service.DefaultConfig())
		if skipped := restored.Restore(f.snapshot(defs)); len(skipped) != 0 {
			t.Fatal(skipped)
		}
		for _, iv := range domain.Intervals() {
			restored.SetWarming(live, iv.Name, false)
		}
		got := run(restored, split, len(events), nil)
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d (%d corrections): after restore, %s", seed, corrections, firstDiff(got, want))
		}
		if len(want) < 10 {
			t.Fatalf("seed %d: only %d alerts after the split", seed, len(want))
		}
	}
}

// TestRestoreOfSeriesLongerThanRetention stops an EVAL: stream whose 1min series
// is longer than its retention. The restored engine must keep the recursive
// indicators of an engine that never stopped (every stored bar is replayed) and
// hold only the retained bars in memory, so a rule created right after the
// restart replays the same bars as in the engine that never stopped.
func TestRestoreOfSeriesLongerThanRetention(t *testing.T) {
	// ema 60 sets the retention to 600 bars and keeps a trace of bars further
	// back; so does the late rsi 50.
	ema60, rsi6, rsi50 := indicatorOp("ema", "1min", 60), indicatorOp("rsi", "1min", 6), indicatorOp("rsi", "1min", 50)
	defs := []rules.Rule{
		streamRule("ema", cmp(price, "gt", ema60), sym),
		streamRule("rsi", cmp(rsi6, "gt", val(60)), sym),
	}
	late := streamRule("late", cmp(rsi50, "gt", val(50)), sym)
	rnd := rand.New(rand.NewPCG(5, 5))
	var ticks []domain.Tick
	px := 100.0
	for m := range 1400 {
		px = math.Round((px+rnd.NormFloat64()*0.3)*100) / 100
		ticks = append(ticks, tk(sym, float64(m*60+rnd.IntN(60)), px))
	}
	split := 1300

	whole, first := newEngine(t, service.DefaultConfig()), newEngine(t, service.DefaultConfig())
	f := newStoreFold()
	for _, r := range defs {
		create(t, whole, r)
		create(t, first, r)
	}
	for _, tick := range ticks[:split] {
		apply(t, whole, tick)
		f.add(apply(t, first, tick))
	}
	restored := newEngine(t, service.DefaultConfig())
	if skipped := restored.Restore(f.snapshot(defs)); len(skipped) != 0 {
		t.Fatal(skipped)
	}
	create(t, whole, late)
	create(t, restored, late)
	var want, got []string
	for _, tick := range ticks[split:] {
		want = append(want, engineLines(apply(t, whole, tick))...)
		got = append(got, engineLines(apply(t, restored, tick))...)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("after restore, %s", firstDiff(got, want))
	}
	for _, name := range []string{"ema@", "rsi@", "late@"} {
		if !slices.ContainsFunc(want, func(l string) bool { return strings.HasPrefix(l, name) }) {
			t.Fatalf("rule %s never fired after the split: %v", name, want)
		}
	}
}
