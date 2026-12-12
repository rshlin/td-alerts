package service_test

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

const sma1m2 condition.OperandKey = "sma(1min,series_type=close,time_period=2)"

// at is t0 plus a clock time offset, for the minute-start timestamps of the feed.
func at(min, sec int) time.Time {
	return t0.Add(time.Duration(min)*time.Minute + time.Duration(sec)*time.Second)
}

// feedTick is a feed tick: its timestamp is the start of the minute (min), and it
// arrives sec seconds into that minute.
func feedTick(symbol string, min, sec int, price float64) domain.Tick {
	return domain.Tick{Symbol: symbol, Price: price, TS: at(min, 0), ReceivedAt: at(min, sec)}
}

// apiBars are bars of length d starting at t0 + from*d, one per close.
func apiBars(d time.Duration, from int, closes ...float64) []indicator.Bar {
	out := make([]indicator.Bar, len(closes))
	for i, c := range closes {
		out[i] = indicator.Bar{Start: t0.Add(time.Duration(from+i) * d), Open: c, High: c, Low: c, Close: c}
	}
	return out
}

func onlyPair(t *testing.T, e *service.Engine) service.WarmPair {
	t.Helper()
	ps := e.Warming()
	if len(ps) != 1 {
		t.Fatalf("warming %+v, want one pair", ps)
	}
	return ps[0]
}

func merge(t *testing.T, e *service.Engine, p service.WarmPair, bars []indicator.Bar, sent time.Time, want service.MergeResult) domain.Step {
	t.Helper()
	res, step := e.Merge(p, bars, sent)
	if res != want {
		t.Fatalf("merge %+v sent %s = %s, want %s", p, sent.Format("15:04:05"), res, want)
	}
	return step
}

func TestWarmUpWaitsForATickAndMergesOnlyClosedBars(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(sma("1min", 2), "gt", val(0)), "BTC/USD"))
	p := onlyPair(t, e)
	if p.Symbol != "BTC/USD" || p.Interval != "1min" || p.Ready || p.Size != domain.MinRetention {
		t.Fatalf("pair %+v", p)
	}
	// Without a tick the API's open bar cannot be told from its closed ones.
	merge(t, e, p, apiBars(time.Minute, -2, 1, 2, 3, 4, 5, 6), at(3, 5), service.MergeWait)

	if step := apply(t, e, feedTick("BTC/USD", 3, 2, 10)); len(step.Alerts) != 0 {
		t.Fatalf("fired while warming: %+v", step.Alerts)
	}
	p = onlyPair(t, e)
	if !p.Ready {
		t.Fatal("not ready after a tick")
	}
	api := apiBars(time.Minute, -2, 1, 2, 3, 4, 5, 6) // 14:58..15:03, 15:03 still open
	api[5] = indicator.Bar{Start: at(3, 0), Open: 7, High: 20, Low: 1, Close: 9}
	step := merge(t, e, p, api, at(3, 5), service.MergeDone)
	if !slices.Equal(step.Rewrite, []domain.SeriesKey{{Symbol: "BTC/USD", Interval: "1min"}}) || len(step.Bars) != 6 {
		t.Fatalf("step %+v", step)
	}
	for i, c := range step.Bars[:5] {
		if c.Bar != api[i] {
			t.Fatalf("closed bar %d = %+v, want %+v", i, c.Bar, api[i])
		}
	}
	if open := step.Bars[5].Bar; open != (indicator.Bar{Start: at(3, 0), Open: 7, High: 20, Low: 1, Close: 10}) {
		t.Fatalf("open candle %+v: the API lends open, high and low, the close is the last tick", open)
	}
	if ps := e.Warming(); len(ps) != 0 {
		t.Fatalf("still warming %+v", ps)
	}
	step = apply(t, e, feedTick("BTC/USD", 3, 20, 11))
	if len(step.Alerts) != 1 || step.Alerts[0].Values[sma1m2] != 4.5 {
		t.Fatalf("alerts %+v, want one with sma 4.5 (15:01 and 15:02)", step.Alerts)
	}
}

func TestWarmUpRetriesUntilTheBarBeforeTheFirstLocalOneIsSettled(t *testing.T) {
	ready := func() (*service.Engine, service.WarmPair) {
		e := newEngine(t, service.DefaultConfig())
		create(t, e, streamRule("r1", cmp(sma("1min", 2), "gt", val(0)), "BTC/USD"))
		apply(t, e, feedTick("BTC/USD", 3, 1, 10)) // the first local candle is 15:03; 15:02 must be settled
		return e, onlyPair(t, e)
	}
	upTo01 := apiBars(time.Minute, -5, 1, 2, 3, 4, 5, 6, 7) // 14:55..15:01

	e, p := ready()
	merge(t, e, p, upTo01, at(3, 30), service.MergeRetry)
	merge(t, e, p, upTo01, at(3, 59), service.MergeRetry)
	// Sent a minute after 15:02 closed, a successful answer without it proves a hole.
	merge(t, e, p, upTo01, at(4, 0), service.MergeDone)

	e, p = ready()
	// A newer bar (here the open one) proves it as well.
	merge(t, e, p, append(slices.Clone(upTo01), apiBars(time.Minute, 3, 9)...), at(3, 10), service.MergeDone)

	e, p = ready()
	// A published minute bar is final.
	merge(t, e, p, apiBars(time.Minute, -5, 1, 2, 3, 4, 5, 6, 7, 8), at(3, 10), service.MergeDone)

	e, p = ready()
	// An empty history (a symbol the API has nothing for) is accepted only after the minute.
	merge(t, e, p, nil, at(3, 10), service.MergeRetry)
	merge(t, e, p, nil, at(4, 0), service.MergeDone)
}

// TestWarmUpOfLongerIntervalsWaitsForTheLastMinute: a 5min bar the API returns
// is built from the minutes published so far, so it proves itself only with a
// newer bar or a minute after it closed.
func TestWarmUpOfLongerIntervalsWaitsForTheLastMinute(t *testing.T) {
	ready := func() (*service.Engine, service.WarmPair) {
		e := newEngine(t, service.DefaultConfig())
		create(t, e, streamRule("r1", cmp(sma("5min", 2), "gt", val(0)), "BTC/USD"))
		apply(t, e, feedTick("BTC/USD", 5, 1, 10)) // first local 5min candle 15:05; 15:00 must be settled
		return e, onlyPair(t, e)
	}
	withNeed := apiBars(5*time.Minute, -3, 1, 2, 3, 4) // 14:45..15:00

	e, p := ready()
	merge(t, e, p, withNeed, at(5, 30), service.MergeRetry)
	merge(t, e, p, withNeed, at(6, 0), service.MergeDone)

	e, p = ready()
	merge(t, e, p, append(slices.Clone(withNeed), apiBars(5*time.Minute, 1, 5)...), at(5, 30), service.MergeDone)
}

// TestWarmUpInTheFirstSecondsOfAMinuteDoesNotDoubleABar: the request goes out at
// 15:05:02 when the API already has 15:04 closed and 15:05 open, but the feed's
// newest tick still carries 15:04 (a new minute arrives up to 4 s late). 15:04 is
// the local open candle, so it closes once, with the next tick.
func TestWarmUpInTheFirstSecondsOfAMinuteDoesNotDoubleABar(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(sma("1min", 2), "gt", val(0)), "BTC/USD"))
	apply(t, e, feedTick("BTC/USD", 3, 30, 30))
	apply(t, e, feedTick("BTC/USD", 4, 10, 41))
	apply(t, e, feedTick("BTC/USD", 4, 62, 40))         // 15:05:02, still 15:04
	api := apiBars(time.Minute, 0, 1, 2, 3, 30, 40, 50) // 15:00 .. 15:05
	step := merge(t, e, onlyPair(t, e), api, at(5, 2), service.MergeDone)
	last := step.Bars[len(step.Bars)-1].Bar
	if n := len(step.Bars); n != 5 || !last.Start.Equal(at(4, 0)) || last.Close != 40 {
		t.Fatalf("bars %+v: 15:04 must be the open candle with the last tick's close", step.Bars)
	}
	step = apply(t, e, feedTick("BTC/USD", 5, 3, 51))
	if len(step.Alerts) != 1 || step.Alerts[0].Values[sma1m2] != 35 {
		t.Fatalf("alerts %+v, want sma (30 + 40) / 2", step.Alerts)
	}
	n := 0
	for _, c := range step.Bars {
		if c.Bar.Start.Equal(at(4, 0)) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("15:04 closed %d times in %+v", n, step.Bars)
	}
}

func TestWarmUpResultOfAnOlderWarmUpIsDiscarded(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(sma("1min", 2), "gt", val(0)), "BTC/USD"))
	apply(t, e, feedTick("BTC/USD", 3, 1, 10))
	old := onlyPair(t, e)
	remove(t, e, "r1")
	bars := apiBars(time.Minute, 0, 1, 2, 3)
	merge(t, e, old, bars, at(3, 5), service.MergeStale) // nobody needs the pair
	create(t, e, streamRule("r2", cmp(sma("1min", 2), "gt", val(0)), "BTC/USD"))
	apply(t, e, feedTick("BTC/USD", 3, 6, 10))
	p := onlyPair(t, e)
	if p.Gen == old.Gen {
		t.Fatal("a new warm-up kept the old generation")
	}
	merge(t, e, old, bars, at(3, 7), service.MergeStale) // a late answer cannot clear the new warm-up
	if len(e.Warming()) != 1 {
		t.Fatal("the late answer cleared the new warm-up")
	}
	merge(t, e, p, bars, at(3, 8), service.MergeDone)
}

// TestResumeWarmsThePairsTheGapCrossed: after the feed subscribes a symbol
// again, its next tick warms up the pairs whose interval it leaves, before it is
// applied; a pair that warms up already waits for that tick again.
func TestResumeWarmsThePairsTheGapCrossed(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", `{"all":[`+cmp(sma("1min", 2), "gt", val(0))+`,`+cmp(sma("1h", 2), "gt", val(0))+`]}`, "BTC/USD"))
	apply(t, e, feedTick("BTC/USD", 3, 1, 10))
	for _, p := range e.Warming() {
		bars := apiBars(time.Minute, -1, 1, 2, 3, 4) // 14:59 .. 15:02
		if p.Interval == "1h" {
			bars = apiBars(time.Hour, -3, 1, 2, 3, 4) // 12:00 .. 15:00 (open)
		}
		merge(t, e, p, bars, at(3, 2), service.MergeDone)
	}
	intervals := func() []string {
		var out []string
		for _, p := range e.Warming() {
			out = append(out, p.Interval)
		}
		return out
	}
	e.Resume([]string{"BTC/USD"})
	apply(t, e, feedTick("BTC/USD", 3, 30, 11)) // same minute: nothing missed
	if got := intervals(); len(got) != 0 {
		t.Fatalf("warming %v after a gap within the minute", got)
	}
	apply(t, e, feedTick("BTC/USD", 10, 1, 12)) // no Resume: a jump of timestamps is no gap
	if got := intervals(); len(got) != 0 {
		t.Fatalf("warming %v without a reconnect", got)
	}
	e.Resume([]string{"BTC/USD"})
	if step := apply(t, e, feedTick("BTC/USD", 20, 1, 13)); len(step.Alerts) != 0 {
		t.Fatalf("stale candles reached the rule: %+v", step.Alerts)
	}
	if got := intervals(); !slices.Equal(got, []string{"1min"}) {
		t.Fatalf("warming %v, want 1min only (the hour did not change)", got)
	}
	p := onlyPair(t, e)
	e.Resume([]string{"BTC/USD"}) // dropped again before the warm-up ended
	if p := onlyPair(t, e); p.Ready {
		t.Fatal("ready before a tick since the new gap")
	}
	// The answer to a request sent before the new gap belongs to the old warm-up.
	merge(t, e, p, apiBars(time.Minute, 15, 1, 2, 3, 4, 5), at(20, 30), service.MergeStale)
	apply(t, e, feedTick("BTC/USD", 65, 1, 14)) // the next hour: 1h warms up too
	if got := intervals(); !slices.Equal(got, []string{"1min", "1h"}) {
		t.Fatalf("warming %v, want both", got)
	}
}

// TestWarmUpTakesTheHourGridFromTheAPI: an exchange whose 1h bars start at :30.
func TestWarmUpTakesTheHourGridFromTheAPI(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(sma("1h", 2), "gt", val(0)), "AAPL"))
	apply(t, e, feedTick("AAPL", 40, 1, 10)) // 15:40
	api := apiBars(time.Hour, -2, 1, 2, 3, 4)
	for i := range api {
		api[i].Start = api[i].Start.Add(-30 * time.Minute) // 12:30 .. 15:30 (open)
	}
	step := merge(t, e, onlyPair(t, e), api, at(40, 5), service.MergeDone)
	if open := step.Bars[len(step.Bars)-1].Bar; !open.Start.Equal(at(30, 0)) || len(step.Bars) != 4 {
		t.Fatalf("bars %+v, want 12:30, 13:30, 14:30 closed and 15:30 open", step.Bars)
	}
	step = apply(t, e, feedTick("AAPL", 91, 1, 11)) // 16:31 closes 15:30
	if len(step.Alerts) != 1 || step.Alerts[0].Values["sma(1h,series_type=close,time_period=2)"] != 6.5 {
		t.Fatalf("alerts %+v, want sma (3 + 10) / 2", step.Alerts)
	}
}

// TestCrossingDuringWarmUpFiresOnceAcrossTwoKills: a reconnect gap starts a
// warm-up while the process runs, which writes the rule's Held step; the price
// crosses the sma during the warm-up, through a kill -9 and a second kill -9
// mid-warm-up. The restored Held is the only previous step across a restart,
// and the end of the warm-up gives exactly one alert.
func TestCrossingDuringWarmUpFiresOnceAcrossTwoKills(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	cfg := service.DefaultConfig()
	ctx := context.Background()
	const sym = "BTC/USD"
	tick := func(d *durable, tk domain.Tick) {
		t.Helper()
		if err := d.stream.OnTick(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	mergeAll := func(d *durable, bars []indicator.Bar, sent time.Time) {
		t.Helper()
		res, err := d.stream.Merge(ctx, onlyPair(t, d.engine), bars, sent)
		if err != nil || res != service.MergeDone {
			t.Fatalf("merge %s %v", res, err)
		}
	}

	d := openDurable(t, path, cfg, 0)
	d.create(t, streamRule("r1", cmp(price, "crosses_above", sma("1min", 2)), sym))
	tick(d, feedTick(sym, 3, 1, 90))
	mergeAll(d, apiBars(time.Minute, 0, 100, 100, 100), at(3, 2))
	tick(d, feedTick(sym, 3, 10, 90)) // complete: 90 below the sma 100
	d.stream.Resume([]string{sym})    // a reconnect
	tick(d, feedTick(sym, 5, 1, 95))  // the gap crossed a minute: warming, Held written
	if n := countRows(t, d, `SELECT count(*) FROM rule_state WHERE held IS NOT NULL`); n != 1 {
		t.Fatalf("held rows %d, want 1", n)
	}
	_ = d.db.Close() // kill -9

	d = openDurable(t, path, cfg, 1)
	d.stream.Resume([]string{sym})
	tick(d, feedTick(sym, 9, 1, 120)) // crossed; still warming, Held kept
	_ = d.db.Close()                  // kill -9 again, mid-warm-up

	d = openDurable(t, path, cfg, 2)
	defer func() { _ = d.db.Close() }()
	d.stream.Resume([]string{sym})
	tick(d, feedTick(sym, 10, 1, 125))
	if got := storedAlerts(t, path); len(got) != 0 {
		t.Fatalf("alerts while warming: %v", got)
	}
	mergeAll(d, apiBars(time.Minute, 0, 100, 100, 100, 100, 100, 100, 110, 110, 110, 110), at(10, 2))
	tick(d, feedTick(sym, 10, 20, 126))
	tick(d, feedTick(sym, 10, 30, 127))
	if got := storedAlerts(t, path); len(got) != 1 {
		t.Fatalf("alerts %v, want one crossing", got)
	}
}

// TestRestartAfterIdleDoesNotRepeatAnAlert: a rule that is true before and after
// a two-minute stop fires once.
func TestRestartAfterIdleDoesNotRepeatAnAlert(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	cfg := service.DefaultConfig()
	ctx := context.Background()
	const sym = "EUR/USD"
	run := func(gen, min int) {
		d := openDurable(t, path, cfg, gen)
		defer func() { _ = d.db.Close() }()
		if gen == 0 {
			d.create(t, streamRule("r1", cmp(sma("1min", 2), "gt", val(1)), sym))
			d.create(t, streamRule("r2", cmp(price, "gt", val(1)), sym))
		}
		d.stream.Resume([]string{sym})
		for i, step := range []domain.Tick{feedTick(sym, min, 1, 1.1), feedTick(sym, min, 30, 1.1), feedTick(sym, min+1, 1, 1.1)} {
			if err := d.stream.OnTick(ctx, step); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				res, err := d.stream.Merge(ctx, onlyPair(t, d.engine), apiBars(time.Minute, min-3, 1.1, 1.1, 1.1), at(min, 2))
				if err != nil || res != service.MergeDone {
					t.Fatalf("merge %s %v", res, err)
				}
			}
		}
		if err := d.stream.Flush(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run(0, 3)
	if got := storedAlerts(t, path); len(got) != 2 {
		t.Fatalf("alerts %v, want r1 and r2 once", got)
	}
	run(1, 6) // two minutes idle, then a restart
	if got := storedAlerts(t, path); len(got) != 2 {
		t.Fatalf("alerts %v after the restart, want the same two", got)
	}
}

// TestKillBeforeTheFirstWarmUpEqualsAnUninterruptedRun: a new rule's pair never
// finished its first warm-up when the process died, so it never had a complete
// step and no Held. The restored previous step is unknown, as it was: the same
// alerts as a run that never stopped (no crossing from the local bars).
func TestKillBeforeTheFirstWarmUpEqualsAnUninterruptedRun(t *testing.T) {
	ctx := context.Background()
	cfg := service.DefaultConfig()
	const sym = "BTC/USD"
	before := []domain.Tick{feedTick(sym, 1, 1, 50), feedTick(sym, 2, 1, 50), feedTick(sym, 3, 1, 50), feedTick(sym, 4, 1, 40)}
	after := []domain.Tick{feedTick(sym, 9, 1, 120), feedTick(sym, 9, 20, 121), feedTick(sym, 9, 40, 122)}
	api := apiBars(time.Minute, 0, 100, 100, 100, 100, 100, 100, 100, 100, 100) // 15:00 .. 15:08
	run := func(path string, kill bool) []string {
		d := openDurable(t, path, cfg, 0)
		d.create(t, streamRule("r1", cmp(price, "crosses_above", sma("1min", 2)), sym))
		for _, tk := range before {
			if err := d.stream.OnTick(ctx, tk); err != nil {
				t.Fatal(err)
			}
		}
		if err := d.stream.Flush(ctx); err != nil {
			t.Fatal(err)
		}
		if kill {
			_ = d.db.Close()
			d = openDurable(t, path, cfg, 1)
		}
		defer func() { _ = d.db.Close() }()
		d.stream.Resume([]string{sym})
		for i, tk := range after {
			if err := d.stream.OnTick(ctx, tk); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				if res, err := d.stream.Merge(ctx, onlyPair(t, d.engine), api, at(9, 2)); err != nil || res != service.MergeDone {
					t.Fatalf("merge %s %v", res, err)
				}
			}
		}
		return storedAlerts(t, path)
	}
	want := run(filepath.Join(t.TempDir(), "db"), false)
	got := run(filepath.Join(t.TempDir(), "db"), true)
	if !slices.Equal(got, want) {
		t.Fatalf("alerts after a kill before the first warm-up %v, uninterrupted %v", got, want)
	}
}

// TestCrossingAcrossARestartWithoutHeldIsMissedNeverDoubled: the pair was warm
// and below the sma when the process died with no warm-up in progress, so no
// Held was stored. Nothing about warm-up is persisted (another instance may own
// the symbol after a restart), so the restarted rule has no previous step and
// crosses_* is false on its first complete step: a crossing exactly across the
// restart is missed. This is the accepted limit; what must hold is that nothing
// fires twice, and that the next real crossing fires once.
func TestCrossingAcrossARestartWithoutHeldIsMissedNeverDoubled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	cfg := service.DefaultConfig()
	ctx := context.Background()
	const sym = "BTC/USD"
	tick := func(d *durable, tk domain.Tick) {
		t.Helper()
		if err := d.stream.OnTick(ctx, tk); err != nil {
			t.Fatal(err)
		}
	}
	d := openDurable(t, path, cfg, 0)
	d.create(t, streamRule("r1", cmp(price, "crosses_above", sma("1min", 2)), sym))
	tick(d, feedTick(sym, 3, 1, 90))
	if res, err := d.stream.Merge(ctx, onlyPair(t, d.engine), apiBars(time.Minute, 0, 100, 100, 100), at(3, 2)); err != nil || res != service.MergeDone {
		t.Fatalf("merge %s %v", res, err)
	}
	tick(d, feedTick(sym, 3, 10, 90)) // complete, below
	if err := d.stream.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	_ = d.db.Close() // kill -9

	d = openDurable(t, path, cfg, 1)
	defer func() { _ = d.db.Close() }()
	d.stream.Resume([]string{sym})
	tick(d, feedTick(sym, 9, 1, 120)) // above: crossed across the restart
	if res, err := d.stream.Merge(ctx, onlyPair(t, d.engine), apiBars(time.Minute, 0, 100, 100, 100, 100, 100, 100, 100, 100, 100), at(9, 2)); err != nil || res != service.MergeDone {
		t.Fatalf("merge %s %v", res, err)
	}
	tick(d, feedTick(sym, 9, 20, 121))
	tick(d, feedTick(sym, 9, 30, 122))
	if got := storedAlerts(t, path); len(got) != 0 {
		t.Fatalf("alerts %v: the crossing across the restart is the accepted miss", got)
	}
	tick(d, feedTick(sym, 9, 40, 80))  // below again
	tick(d, feedTick(sym, 9, 50, 130)) // a real crossing
	tick(d, feedTick(sym, 9, 55, 131))
	if got := storedAlerts(t, path); len(got) != 1 {
		t.Fatalf("alerts %v, want the later crossing once", got)
	}
}

func countRows(t *testing.T, d *durable, query string, args ...any) int {
	t.Helper()
	var n int
	if err := d.db.Read.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A new indicator on a warm live pair with less history than it needs warms the
// pair up again; one the history covers does not.
func TestNewLongerIndicatorOnAWarmPairWarmsItUp(t *testing.T) {
	e := newEngine(t, service.DefaultConfig())
	create(t, e, streamRule("r1", cmp(sma("1min", 2), "gt", val(0)), "BTC/USD"))
	apply(t, e, feedTick("BTC/USD", 3, 2, 10))
	merge(t, e, onlyPair(t, e), apiBars(time.Minute, -2, 1, 2, 3, 4, 5, 6), at(3, 5), service.MergeDone)

	create(t, e, streamRule("r2", cmp(sma("1min", 5), "gt", val(0)), "BTC/USD"))
	if ps := e.Warming(); len(ps) != 0 {
		t.Fatalf("warming %+v, want none: 5 closed bars cover sma 5", ps)
	}
	create(t, e, streamRule("r3", cmp(sma("1min", 6), "gt", val(0)), "BTC/USD"))
	if p := onlyPair(t, e); p.Symbol != "BTC/USD" || p.Interval != "1min" {
		t.Fatalf("pair %+v", p)
	}
}
