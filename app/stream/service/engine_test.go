package service_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/platform/apperr"
	rules "td-alerts/app/rules/domain"
	rulesvc "td-alerts/app/rules/service"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

var _ rulesvc.Engine = (*service.Engine)(nil)

const sym = "EVAL:A"

func TestFireOnTransitionRearmAfterFalse(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), sym))
	var got []string
	for i, p := range []float64{99, 101, 102, 101, 100, 101, 101} {
		if len(fired(apply(t, e, tk(sym, float64(i), p)))) > 0 {
			got = append(got, "fire")
		} else {
			got = append(got, "-")
		}
	}
	want := []string{"-", "fire", "-", "-", "-", "fire", "-"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestOrder(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), sym))
	// Equal timestamps are fine.
	apply(t, e, tk(sym, 10, 99), tk(sym, 10, 99))

	_, err := e.Apply(context.Background(), []domain.Tick{tk("EVAL:B", 0, 1), tk(sym, 11, 101), tk(sym, 10.5, 101)})
	var oe *service.OrderError
	if !errors.As(err, &oe) || oe.Index != 2 || oe.Symbol != sym {
		t.Fatalf("err = %v, want OrderError at index 2", err)
	}
	if !errors.Is(err, domain.ErrOutOfOrder) || !errors.Is(err, apperr.Invalid) {
		t.Fatalf("err = %v: want ErrOutOfOrder and apperr.Invalid", err)
	}
	const msg = "ticks[2]: EVAL:A timestamp 2026-12-12T15:00:10.500Z is before the previous tick"
	if !strings.HasPrefix(err.Error(), msg) {
		t.Fatalf("message %q, want prefix %q", err, msg)
	}
	// Ticks older than the stored previous tick are rejected too.
	if _, err := e.Apply(context.Background(), []domain.Tick{tk(sym, 9, 1)}); !errors.Is(err, domain.ErrOutOfOrder) {
		t.Fatalf("err = %v, want out of order", err)
	}
	// Nothing of the rejected batch was applied: 10.5 s is still acceptable and
	// the rule fires on it, so the earlier 101 at 11 s never counted.
	step := apply(t, e, tk(sym, 10.5, 101))
	if got := fired(step); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v", got)
	}
	if len(step.Symbols) != 1 || step.Symbols[0].Symbol != sym {
		t.Fatalf("symbols %+v: EVAL:B must not have been applied", step.Symbols)
	}
}

func TestCrossesUsesPreviousTickOfSymbol(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	apply(t, e, tk(sym, 0, 99))
	// A rule created mid-stream compares against the last tick.
	create(t, e, streamRule("r1", cmp(price, "crosses_above", val(100)), sym, "EVAL:B"))
	step := apply(t, e, tk(sym, 1, 101), tk("EVAL:B", 1, 101))
	// EVAL:B has no previous tick: no crossing.
	if got := fired(step); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v", got)
	}
	// A new rule is evaluated from the next tick only.
	create(t, e, streamRule("r2", cmp(price, "gt", val(100)), sym))
	if got := fired(apply(t, e, tk(sym, 2, 102))); !slices.Equal(got, []string{"r2@" + sym}) {
		t.Fatalf("fired %v", got)
	}
}

func TestAlertFields(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", `{"all":[`+cmp(price, "gt", val(100))+`,`+cmp(sma("1min", 2), "gt", val(1))+`]}`, sym))
	step := apply(t, e, tk(sym, 0, 101), tk(sym, 60, 101), tk(sym, 120, 105))
	if len(step.Alerts) != 1 {
		t.Fatalf("alerts %+v", step.Alerts)
	}
	a := step.Alerts[0]
	tick := tk(sym, 120, 105)
	if a.ID != "a1" || a.UserID != "u1" || a.RuleID != "r1" || a.Symbol != sym ||
		!a.TriggeredAt.Equal(tick.TS) || !a.DetectedAt.Equal(detected) {
		t.Fatalf("alert %+v", a)
	}
	smaKey := condition.OperandKey("sma(1min,series_type=close,time_period=2)")
	want := map[condition.OperandKey]float64{
		"price": 105, smaKey: 101, service.FeedTimeKey: float64(tick.TS.UnixMilli()),
	}
	if len(a.Values) != len(want) {
		t.Fatalf("values %v, want %v", a.Values, want)
	}
	for k, v := range want {
		if a.Values[k] != v {
			t.Fatalf("values %v, want %v", a.Values, want)
		}
	}
	if len(step.RuleStates) != 1 || !step.RuleStates[0].Active || step.RuleStates[0].Held != nil {
		t.Fatalf("rule states %+v", step.RuleStates)
	}
	// Two closed 1min candles, then the open candle of each interval.
	if len(step.Bars) != 5 || step.Bars[1].Interval != "1min" || step.Bars[2].Bar.Close != 105 {
		t.Fatalf("bars %+v", step.Bars)
	}
}

// warmUp builds two closed 1min candles at 60000 so that sma(1min,2) = 60000 on
// the tick at 120 s.
func warmUp(t *testing.T, e *service.Engine) {
	t.Helper()
	apply(t, e, tk(sym, 0, 60000), tk(sym, 60, 60000), tk(sym, 120, 60000))
}

func TestUnknownHoldsLastCompleteStepAndDoesNotGetStuck(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	cond := `{"all":[` + cmp(price, "gt", val(50000)) + `,` + cmp(price, "crosses_above", sma("1min", 2)) + `]}`
	create(t, e, streamRule("r1", cond, sym))
	warmUp(t, e)

	e.SetWarming(sym, "1min", true)
	step := apply(t, e, tk(sym, 130, 60100))
	if len(step.Alerts) != 0 {
		t.Fatalf("unknown step fired: %+v", step.Alerts)
	}
	smaKey := condition.OperandKey("sma(1min,series_type=close,time_period=2)")
	wantHeld := condition.Frame{"price": condition.Of(60000), smaKey: condition.Of(60000)}
	if len(step.RuleStates) != 1 || step.RuleStates[0].Active || !equalFrames(step.RuleStates[0].Held, wantHeld) {
		t.Fatalf("rule states %+v, want held %v", step.RuleStates, wantHeld)
	}
	// Still warming: nothing changes, nothing is written.
	if step := apply(t, e, tk(sym, 140, 60200)); len(step.Alerts)+len(step.RuleStates) != 0 {
		t.Fatalf("step %+v", step)
	}

	// The first complete step compares against the held one: one alert.
	e.SetWarming(sym, "1min", false)
	step = apply(t, e, tk(sym, 150, 60300))
	if got := fired(step); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v", got)
	}
	if len(step.RuleStates) != 1 || !step.RuleStates[0].Active || step.RuleStates[0].Held != nil {
		t.Fatalf("rule states %+v: want active, held cleared", step.RuleStates)
	}
	// Not stuck: back below and above again fires again.
	apply(t, e, tk(sym, 160, 59000))
	if got := fired(apply(t, e, tk(sym, 170, 61000))); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v", got)
	}
}

func TestNewRuleDuringWarmUpIsNotStuck(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	warmUp(t, e)
	e.SetWarming(sym, "1min", true)
	cond := `{"all":[` + cmp(price, "gt", val(50000)) + `,` + cmp(price, "crosses_above", sma("1min", 2)) + `]}`
	create(t, e, streamRule("r1", cond, sym))
	if step := apply(t, e, tk(sym, 130, 59000), tk(sym, 140, 61000)); len(step.Alerts)+len(step.RuleStates) != 0 {
		t.Fatalf("step %+v: no complete step yet, nothing to hold", step)
	}
	e.SetWarming(sym, "1min", false)
	// The previous step is the previous tick, whose sma was unknown: no crossing.
	if step := apply(t, e, tk(sym, 150, 61000)); len(step.Alerts) != 0 {
		t.Fatalf("fired across unknown previous step: %+v", step.Alerts)
	}
	apply(t, e, tk(sym, 160, 59000))
	if got := fired(apply(t, e, tk(sym, 170, 61000))); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v", got)
	}
}

func TestUnknownNeitherFiresNorRearms(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(sma("1min", 2), "gt", val(100)), sym))
	warmUp(t, e)
	e.SetWarming(sym, "1min", true)
	step := apply(t, e, tk(sym, 130, 60000))
	// Held appears; active stays true.
	if len(step.Alerts) != 0 || len(step.RuleStates) != 1 || !step.RuleStates[0].Active || step.RuleStates[0].Held == nil {
		t.Fatalf("step %+v", step)
	}
	e.SetWarming(sym, "1min", false)
	step = apply(t, e, tk(sym, 140, 60000))
	if len(step.Alerts) != 0 {
		t.Fatalf("unknown rearmed the rule: %+v", step.Alerts)
	}
	if len(step.RuleStates) != 1 || !step.RuleStates[0].Active || step.RuleStates[0].Held != nil {
		t.Fatalf("rule states %+v", step.RuleStates)
	}
}

func TestDecidedDespiteUnknown(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	// any with a true child is true even while the indicator is unknown.
	create(t, e, streamRule("r1", `{"any":[`+cmp(price, "gt", val(100))+`,`+cmp(sma("1min", 2), "gt", val(1))+`]}`, sym))
	e.SetWarming(sym, "1min", true)
	if got := fired(apply(t, e, tk(sym, 0, 101))); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v", got)
	}
}

func TestForgetErasesPreviousTick(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(price, "crosses_above", val(100)), "BTC/USD"))
	apply(t, e, tk("BTC/USD", 0, 99))
	step := e.Forget([]string{"BTC/USD"})
	if !slices.Equal(step.Forget, []string{"BTC/USD"}) {
		t.Fatalf("forget %v", step.Forget)
	}
	if got := fired(apply(t, e, tk("BTC/USD", 7200, 101))); len(got) != 0 {
		t.Fatalf("crossing across the gap: %v", got)
	}
	// The last tick is kept after Forget: an older minute is a correction, not a new last tick.
	if step := apply(t, e, tk("BTC/USD", 1, 1)); len(step.Symbols) != 0 || len(step.Alerts) != 0 {
		t.Fatalf("older minute after Forget applied as a tick: %+v", step)
	}
}

func TestChange(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	ctx := context.Background()
	boom := errors.New("boom")
	r1 := streamRule("r1", cmp(price, "gt", val(100)), sym)

	// persist fails: the rule is not indexed.
	if err := e.Change(ctx, rules.Change{Kind: rules.ChangeCreate, Rule: r1}, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if got := fired(apply(t, e, tk(sym, 0, 101))); len(got) != 0 {
		t.Fatalf("fired %v", got)
	}
	// An invalid condition is rejected before persist.
	called := false
	bad := streamRule("r2", `{"left":{"price":{}}}`, sym)
	err := e.Change(ctx, rules.Change{Kind: rules.ChangeCreate, Rule: bad}, func(context.Context) error { called = true; return nil })
	if !errors.Is(err, apperr.Invalid) || called {
		t.Fatalf("err = %v, persist called %v", err, called)
	}
	// A daily rule is persisted and not evaluated.
	called = false
	daily := streamRule("d1", cmp(`{"indicator":{"name":"rsi","interval":"1day"}}`, "gt", val(0)), sym)
	if err := e.Change(ctx, rules.Change{Kind: rules.ChangeCreate, Rule: daily}, func(context.Context) error { called = true; return nil }); err != nil || !called {
		t.Fatalf("err = %v, persist called %v", err, called)
	}

	create(t, e, r1)
	if got := fired(apply(t, e, tk(sym, 1, 101))); !slices.Equal(got, []string{"r1@" + sym}) {
		t.Fatalf("fired %v", got)
	}
	// Delete: persist fails, the rule stays.
	del := rules.Change{Kind: rules.ChangeDelete, Rule: rules.Rule{ID: "r1"}}
	if err := e.Change(ctx, del, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	apply(t, e, tk(sym, 2, 99))
	if got := fired(apply(t, e, tk(sym, 3, 101))); len(got) != 1 {
		t.Fatalf("fired %v", got)
	}
	remove(t, e, "r1")
	apply(t, e, tk(sym, 4, 99))
	if got := fired(apply(t, e, tk(sym, 5, 101))); len(got) != 0 {
		t.Fatalf("deleted rule fired: %v", got)
	}
}

func TestLiveSymbolsTrackOnlyNeededIntervals(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(sma("5min", 2), "gt", val(1)), "BTC/USD", sym))
	if got := e.Wanted(); len(got) != 1 || got["BTC/USD"] != 1 {
		t.Fatalf("wanted %v", got)
	}
	step := apply(t, e, tk("BTC/USD", 0, 1), tk("BTC/USD", 3600, 2), tk(sym, 0, 1), tk(sym, 3600, 2))
	var got []string
	for _, c := range step.Bars {
		got = append(got, c.Symbol+" "+c.Interval)
	}
	// Closed candles, then the open ones.
	want := []string{"BTC/USD 5min", sym + " 1min", sym + " 5min", sym + " 1h", "BTC/USD 5min", sym + " 1min", sym + " 5min", sym + " 1h"}
	if !slices.Equal(got, want) {
		t.Fatalf("bars %v, want %v", got, want)
	}
	remove(t, e, "r1")
	if got := e.Wanted(); len(got) != 0 {
		t.Fatalf("wanted %v", got)
	}
}

func TestIdleSymbolsAreEvicted(t *testing.T) {
	e := newEngine(t, service.Config{MaxIdleSymbols: 1})
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), "EVAL:P"))
	step := apply(t, e, tk("EVAL:X", 0, 1), tk("EVAL:Y", 0, 1), tk("EVAL:P", 0, 1))
	if !slices.Equal(step.Evict, []string{"EVAL:X"}) || len(step.Forget) != 0 {
		t.Fatalf("evict %v forget %v", step.Evict, step.Forget)
	}
	if got := symbolNames(step); !slices.Equal(got, []string{"EVAL:Y", "EVAL:P"}) {
		t.Fatalf("symbols %v", got)
	}
}

func TestEvictedAndRecreatedInOneBatchKeepsOnlyNewBars(t *testing.T) {
	e := newEngine(t, service.Config{MaxIdleSymbols: 1})
	// X closes its 15:00 candle, is evicted by Y, and comes back at 15:02.
	step := apply(t, e, tk("EVAL:X", 0, 1), tk("EVAL:X", 60, 2), tk("EVAL:Y", 0, 1), tk("EVAL:X", 120, 3))
	if !slices.Equal(step.Evict, []string{"EVAL:X", "EVAL:Y"}) {
		t.Fatalf("evict %v", step.Evict)
	}
	if got := symbolNames(step); !slices.Equal(got, []string{"EVAL:X"}) || step.Symbols[0].LastPrice != 3 {
		t.Fatalf("symbols %+v", step.Symbols)
	}
	// Only the new incarnation's open candles: one per interval, all at price 3.
	if len(step.Bars) != 3 {
		t.Fatalf("bars %+v", step.Bars)
	}
	for _, c := range step.Bars {
		if c.Symbol != "EVAL:X" || c.Bar.Open != 3 {
			t.Fatalf("bars %+v: the evicted incarnation leaked", step.Bars)
		}
	}
}

func TestLivePairsWarmUntilCleared(t *testing.T) {
	const live = "BTC/USD"
	smaKey := sma("1min", 2)
	def := streamRule("r1", cmp(smaKey, "gt", val(100)), live)
	// Stored: active, and bars whose sma (50) is stale: a tick with them would
	// rearm the rule, and the warmed-up value (200) would then fire it twice.
	bar := func(min int, c float64) domain.Candle {
		return domain.Candle{Symbol: live, Interval: "1min", Bar: indicator.Bar{Start: t0.Add(time.Duration(min) * time.Minute), Open: c, High: c, Low: c, Close: c}}
	}
	e := newEngine(t, service.DefaultConfig())
	skipped := e.Restore(service.Snapshot{
		Rules:   []rules.Rule{def},
		States:  []rules.RuleState{{RuleID: "r1", Symbol: live, Active: true}},
		Symbols: []domain.SymbolState{{Symbol: live, LastTick: t0.Add(2 * time.Minute), LastPrice: 50}},
		Bars:    []domain.Candle{bar(0, 50), bar(1, 50), bar(2, 50)},
	})
	if len(skipped) != 0 {
		t.Fatal(skipped)
	}
	step := apply(t, e, tk(live, 600, 50))
	if len(step.Alerts) != 0 || len(step.RuleStates) != 0 {
		t.Fatalf("stale tick changed the rule: %+v", step)
	}
	e.SetWarming(live, "1min", false)
	if step := apply(t, e, tk(live, 610, 200)); len(step.Alerts) != 0 {
		t.Fatalf("fired twice: %+v", step.Alerts)
	}

	// A rule created on a new live pair is unknown too until warm-up clears it.
	e2 := newEngine(t, service.DefaultConfig())
	create(t, e2, streamRule("r2", cmp(sma("5min", 2), "lt", val(1e9)), "ETH/USD"))
	// Two closed 5min candles: the sma has a value, but the pair is not warm.
	if step := apply(t, e2, tk("ETH/USD", 0, 1), tk("ETH/USD", 300, 1), tk("ETH/USD", 600, 1)); len(step.Alerts) != 0 {
		t.Fatalf("fired before warm-up: %+v", step.Alerts)
	}
	e2.SetWarming("ETH/USD", "5min", false)
	if got := fired(apply(t, e2, tk("ETH/USD", 610, 1))); !slices.Equal(got, []string{"r2@ETH/USD"}) {
		t.Fatalf("fired %v after warm-up", got)
	}
}

func symbolNames(step domain.Step) []string {
	var names []string
	for _, s := range step.Symbols {
		names = append(names, s.Symbol)
	}
	return names
}

func equalFrames(a, b condition.Frame) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// TestRestoreContinuesLikeUninterrupted stops an engine mid-stream, restores a
// new one from what the Steps would have stored, and requires the same alerts
// afterwards as an engine that never stopped. The stream forgets rule symbols
// (one right before the stop) and evicts idle EVAL: symbols, and a rule created
// after the stop on an idle symbol must see the same history.
func TestRestoreContinuesLikeUninterrupted(t *testing.T) {
	cfg := service.Config{MaxIdleSymbols: 2}
	all := []string{"EVAL:A", "EVAL:B", "EVAL:I1", "EVAL:I2", "EVAL:I3"}
	for seed := range uint64(5) {
		rnd := rand.New(rand.NewPCG(seed, 11))
		g := gen{rnd}
		var defs []rules.Rule
		for i := range 8 {
			defs = append(defs, streamRule(fmt.Sprintf("r%d", i), g.condition(2), "EVAL:A", "EVAL:B"))
		}
		late := streamRule("late", g.condition(2), "EVAL:I1", "EVAL:A")

		type event struct {
			tick   domain.Tick
			forget string
		}
		var events []event
		ts, px := t0, 100.0
		for range 1500 {
			if rnd.IntN(40) == 0 {
				events = append(events, event{forget: all[rnd.IntN(2)]})
				continue
			}
			ts = ts.Add(time.Duration(rnd.IntN(40)) * time.Second)
			px = math.Round((px+rnd.NormFloat64()*0.3)*100) / 100
			events = append(events, event{tick: domain.Tick{Symbol: all[rnd.IntN(len(all))], Price: px, TS: ts, ReceivedAt: ts}})
		}
		split := 700 + rnd.IntN(100)
		events[split-1] = event{forget: "EVAL:A"}
		lateAt := split + 200

		run := func(e *service.Engine, from, to int, onStep func(domain.Step)) []string {
			var lines []string
			for i := from; i < to; i++ {
				if i == lateAt {
					create(t, e, late)
				}
				var step domain.Step
				if ev := events[i]; ev.forget != "" {
					step = e.Forget([]string{ev.forget})
				} else {
					step = apply(t, e, ev.tick)
				}
				lines = append(lines, engineLines(step)...)
				if onStep != nil {
					onStep(step)
				}
			}
			return lines
		}

		whole := newEngine(t, cfg)
		first := newEngine(t, cfg)
		for _, r := range defs {
			create(t, whole, r)
			create(t, first, r)
		}
		run(whole, 0, split, nil)
		want := run(whole, split, len(events), nil)

		// The fold does what the store does: Evict, upserts, then Forget.
		states := map[[2]string]rules.RuleState{}
		symbols := map[string]domain.SymbolState{}
		bars := map[string]domain.Candle{}
		var barOrder []string
		run(first, 0, split, func(step domain.Step) {
			for _, n := range step.Evict {
				delete(symbols, n)
				for k, c := range bars {
					if c.Symbol == n {
						delete(bars, k)
					}
				}
			}
			for _, st := range step.RuleStates {
				states[[2]string{st.RuleID, st.Symbol}] = st
			}
			for _, s := range step.Symbols {
				symbols[s.Symbol] = s
			}
			for _, c := range step.Bars {
				k := c.Symbol + " " + c.Interval + " " + c.Bar.Start.String()
				barOrder = append(barOrder, k)
				bars[k] = c
			}
			for _, n := range step.Forget {
				delete(symbols, n)
			}
		})
		snap := service.Snapshot{Rules: defs}
		for _, st := range states {
			snap.States = append(snap.States, st)
		}
		for _, s := range symbols {
			snap.Symbols = append(snap.Symbols, s)
		}
		// Oldest first per series: order by start, as a store query would.
		seen := map[string]bool{}
		for _, k := range barOrder {
			if c, ok := bars[k]; ok && !seen[k] {
				seen[k] = true
				snap.Bars = append(snap.Bars, c)
			}
		}
		slices.SortStableFunc(snap.Bars, func(a, b domain.Candle) int { return a.Bar.Start.Compare(b.Bar.Start) })
		// Evicted symbols leave nothing behind: at most MaxIdleSymbols idle ones
		// are stored, and no bar outlives its symbol's eviction.
		idle := map[string]bool{}
		for _, c := range bars {
			if strings.HasPrefix(c.Symbol, "EVAL:I") {
				idle[c.Symbol] = true
			}
		}
		if len(idle) > cfg.MaxIdleSymbols {
			t.Fatalf("seed %d: bars of %d idle symbols stored: %v", seed, len(idle), idle)
		}
		if _, ok := symbols["EVAL:A"]; ok {
			t.Fatalf("seed %d: EVAL:A was forgotten right before the stop", seed)
		}

		restored := newEngine(t, cfg)
		if skipped := restored.Restore(snap); len(skipped) != 0 {
			t.Fatal(skipped)
		}
		got := run(restored, split, len(events), nil)
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d: after restore, %s", seed, firstDiff(got, want))
		}
		if len(want) == 0 {
			t.Fatalf("seed %d: no alerts after the split", seed)
		}
		if !slices.ContainsFunc(want, func(l string) bool { return strings.HasPrefix(l, "late@") }) {
			t.Logf("seed %d: the late rule never fired", seed)
		}
	}
}

// firstDiff describes the first line where got and want differ.
func firstDiff(got, want []string) string {
	for i := range max(len(got), len(want)) {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			return fmt.Sprintf("line %d of %d/%d differs\n got  %s\n want %s", i, len(got), len(want), g, w)
		}
	}
	return "equal"
}

// Restore with more stored idle symbols than MaxIdleSymbols allows keeps the
// newest ones: the bars of a symbol the symbols loop evicted do not bring it back
// (which would evict the kept one and lose its last tick).
func TestRestoreDropsBarsOfEvictedIdleSymbols(t *testing.T) {
	var snap service.Snapshot
	for i, name := range []string{"EVAL:I1", "EVAL:I2", "EVAL:I3"} {
		ts := t0.Add(time.Duration(i) * time.Second)
		snap.Symbols = append(snap.Symbols, domain.SymbolState{Symbol: name, LastTick: ts, LastPrice: 10})
		snap.Bars = append(snap.Bars, domain.Candle{Symbol: name, Interval: "1min",
			Bar: indicator.Bar{Start: t0, Open: 10, High: 10, Low: 10, Close: 10}})
	}
	e := newEngine(t, service.Config{MaxIdleSymbols: 1})
	if skipped := e.Restore(snap); len(skipped) != 0 {
		t.Fatal(skipped)
	}
	step := apply(t, e, tk("EVAL:I3", 5, 11))
	if !slices.Equal(step.Evict, []string{"EVAL:I1", "EVAL:I2"}) {
		t.Fatalf("evict %v, want EVAL:I1 and EVAL:I2 only", step.Evict)
	}
}
