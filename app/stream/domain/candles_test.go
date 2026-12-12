package domain

import (
	"math"
	"math/rand"
	"slices"
	"testing"
	"time"

	"td-alerts/app/indicator"
)

// fakeSMA is the mean of the last n closes; not ready before n bars.
type fakeSMA struct {
	n      int
	closes []float64
	count  int
}

func (f *fakeSMA) Update(b indicator.Bar) {
	f.count++
	f.closes = append(f.closes, b.Close)
	if len(f.closes) > f.n {
		f.closes = f.closes[1:]
	}
}

func (f *fakeSMA) Ready() bool { return f.count >= f.n }

func (f *fakeSMA) Value(output string) (float64, bool) {
	if output != "sma" || !f.Ready() {
		return 0, false
	}
	sum := 0.0
	for _, c := range f.closes {
		sum += c
	}
	return sum / float64(f.n), true
}

var t0 = time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)

func tick(sec int, price float64) Tick {
	ts := t0.Add(time.Duration(sec) * time.Second)
	return Tick{Symbol: "BTC/USD", Price: price, TS: ts, ReceivedAt: ts}
}

// naiveBars groups ticks into closed bars from scratch, dropping the last open one.
func naiveBars(ticks []Tick, iv Interval) []indicator.Bar {
	var bars []indicator.Bar
	for _, tk := range ticks {
		st := iv.Start(tk.TS)
		if n := len(bars); n > 0 && bars[n-1].Start.Equal(st) {
			b := &bars[n-1]
			b.High, b.Low, b.Close = max(b.High, tk.Price), min(b.Low, tk.Price), tk.Price
			continue
		}
		bars = append(bars, indicator.Bar{Start: st, Open: tk.Price, High: tk.Price, Low: tk.Price, Close: tk.Price})
	}
	if len(bars) > 0 {
		bars = bars[:len(bars)-1]
	}
	return bars
}

func TestRandomStreamsMatchRecomputation(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewSource(seed))
		sym := NewSymbol("BTC/USD", time.Time{})
		ivs := Intervals()
		fakes := map[string]*fakeSMA{}
		for _, iv := range ivs {
			f := &fakeSMA{n: 3}
			fakes[iv.Name] = f
			sym.Track(iv).Attach("sma", f, 3)
		}
		var ticks []Tick
		ts := t0
		var emitted []Candle
		for range 600 {
			// Mostly small steps, sometimes equal timestamps, sometimes long gaps.
			switch r := rng.Intn(10); {
			case r < 2:
			case r < 9:
				ts = ts.Add(time.Duration(rng.Intn(70)) * time.Second)
			default:
				ts = ts.Add(time.Duration(rng.Intn(3*3600)) * time.Second)
			}
			tk := Tick{Symbol: "BTC/USD", Price: math.Round(rng.Float64()*10000) / 100, TS: ts}
			ticks = append(ticks, tk)
			closed, err := sym.Apply(tk)
			if err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			emitted = append(emitted, closed...)
			for _, iv := range ivs {
				want := &fakeSMA{n: 3}
				for _, b := range naiveBars(ticks, iv) {
					want.Update(b)
				}
				got, _ := sym.Series(iv)
				ind, _ := got.Indicator("sma")
				gv, gok := ind.Value("sma")
				wv, wok := want.Value("sma")
				if gok != wok || gv != wv {
					t.Fatalf("seed %d tick %d %s: got %v,%v want %v,%v", seed, len(ticks), iv.Name, gv, gok, wv, wok)
				}
			}
		}
		for _, iv := range ivs {
			var got []indicator.Bar
			for _, c := range emitted {
				if c.Interval == iv.Name {
					if c.Symbol != "BTC/USD" {
						t.Fatalf("candle symbol %q", c.Symbol)
					}
					got = append(got, c.Bar)
				}
			}
			if !slices.Equal(got, naiveBars(ticks, iv)) {
				t.Fatalf("seed %d %s: emitted candles differ from recomputation", seed, iv.Name)
			}
		}
	}
}

func TestBoundaryTickBelongsToNewCandle(t *testing.T) {
	sym := NewSymbol("BTC/USD", time.Time{})
	sym.Track(Min1)
	for _, tk := range []Tick{tick(0, 10), tick(59, 12)} {
		if c, _ := sym.Apply(tk); len(c) != 0 {
			t.Fatalf("closed early: %v", c)
		}
	}
	c, err := sym.Apply(tick(60, 20)) // exactly 09:01:00
	if err != nil || len(c) != 1 {
		t.Fatalf("closed = %v, err %v", c, err)
	}
	want := indicator.Bar{Start: t0, Open: 10, High: 12, Low: 10, Close: 12}
	if c[0].Bar != want || c[0].Interval != "1min" {
		t.Errorf("closed bar = %+v, want %+v", c[0], want)
	}
	s, _ := sym.Series(Min1)
	if o, _ := s.Open(); o.Start != t0.Add(time.Minute) || o.Open != 20 {
		t.Errorf("open = %+v", o)
	}
}

func TestHourAlignedToUTC(t *testing.T) {
	loc := time.FixedZone("x", 5*3600+1800)
	ts := time.Date(2026, 12, 12, 14, 29, 59, 0, loc) // 08:59:59 UTC
	if got, want := Hour1.Start(ts), time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("1h start = %v, want %v", got, want)
	}
	if got, want := Min5.Start(t0.Add(9*time.Minute+59*time.Second)), t0.Add(5*time.Minute); !got.Equal(want) {
		t.Errorf("5min start = %v, want %v", got, want)
	}
}

func TestEmptyIntervalsProduceNoCandle(t *testing.T) {
	sym := NewSymbol("BTC/USD", time.Time{})
	sym.Track(Min1)
	apply(t, sym, tick(0, 1))
	c, _ := sym.Apply(tick(10*60+5, 2)) // nine empty minutes in between
	if len(c) != 1 {
		t.Fatalf("closed %d candles, want 1", len(c))
	}
	s, _ := sym.Series(Min1)
	if got := s.Bars(); len(got) != 1 {
		t.Errorf("bars = %d, want 1", len(got))
	}
}

func TestEqualTimestampsAllowedOlderRejected(t *testing.T) {
	sym := NewSymbol("BTC/USD", time.Time{})
	s := sym.Track(Min1)
	apply(t, sym, tick(30, 1))
	if _, err := sym.Apply(tick(30, 5)); err != nil {
		t.Fatalf("equal timestamp rejected: %v", err)
	}
	if _, err := sym.Apply(tick(29, 9)); err != ErrOutOfOrder {
		t.Fatalf("err = %v, want ErrOutOfOrder", err)
	}
	if o, _ := s.Open(); o.High != 5 || o.Close != 5 {
		t.Errorf("rejected tick changed the candle: %+v", o)
	}
	// The order survives a restart: the stored last tick is the floor.
	again := NewSymbol("BTC/USD", t0.Add(30*time.Second))
	if _, err := again.Apply(tick(10, 1)); err != ErrOutOfOrder {
		t.Errorf("err = %v, want ErrOutOfOrder after restore", err)
	}
}

func TestIndicatorsSeeBarOnceBeforeCaller(t *testing.T) {
	sym := NewSymbol("BTC/USD", time.Time{})
	f := &fakeSMA{n: 1}
	sym.Track(Min1).Attach("sma", f, 1)
	apply(t, sym, tick(0, 7))
	if f.count != 0 {
		t.Fatal("indicator fed with an open candle")
	}
	apply(t, sym, tick(61, 9))
	// By the time Apply returns, the closed bar is already in the indicator.
	if v, ok := f.Value("sma"); !ok || v != 7 || f.count != 1 {
		t.Errorf("sma = %v,%v after %d updates, want 7 after 1", v, ok, f.count)
	}
}

func TestRetentionBounds(t *testing.T) {
	for _, c := range []struct{ period, want int }{{0, 500}, {14, 500}, {50, 500}, {51, 510}, {200, 2000}, {500, 5000}, {10000, 5000}} {
		if got := Retention(c.period); got != c.want {
			t.Errorf("Retention(%d) = %d, want %d", c.period, got, c.want)
		}
	}
	sym := NewSymbol("BTC/USD", time.Time{})
	s := sym.Track(Min1)
	for i := range 700 {
		apply(t, sym, tick(i*60, float64(i)))
	}
	bars := s.Bars()
	if len(bars) != 500 {
		t.Fatalf("kept %d bars, want 500", len(bars))
	}
	if bars[len(bars)-1].Close != 698 || bars[0].Close != 199 {
		t.Errorf("kept the wrong bars: first %v last %v", bars[0].Close, bars[len(bars)-1].Close)
	}
	// A larger period keeps more.
	s.Attach("big", &fakeSMA{n: 80}, 80)
	for i := 700; i < 1500; i++ {
		apply(t, sym, tick(i*60, float64(i)))
	}
	if n := len(s.Bars()); n != 800 {
		t.Errorf("kept %d bars with period 80, want 800", n)
	}
}

func TestReplayRestoreEqualsLive(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	live := NewSymbol("BTC/USD", time.Time{})
	ls := live.Track(Min1)
	lf := &fakeSMA{n: 20}
	ls.Attach("sma", lf, 20)
	ts := t0
	for range 1500 {
		ts = ts.Add(time.Duration(rng.Intn(90)) * time.Second)
		apply(t, live, Tick{Symbol: "BTC/USD", Price: rng.Float64() * 100, TS: ts})
	}
	stored := ls.Bars()
	if len(stored) > 500 {
		t.Fatalf("stored %d bars, over retention", len(stored))
	}

	restored := NewSeries("BTC/USD", Min1)
	restored.Restore(stored)
	rf := &fakeSMA{n: 20}
	restored.Attach("sma", rf, 20)
	lv, lok := lf.Value("sma")
	rv, rok := rf.Value("sma")
	if lok != rok || lv != rv {
		t.Errorf("restored sma = %v,%v, live %v,%v", rv, rok, lv, lok)
	}
	if !slices.Equal(restored.Bars(), stored) {
		t.Error("restored bars differ")
	}
}

func TestRestoredSeriesIgnoresStaleInterval(t *testing.T) {
	s := NewSeries("BTC/USD", Min1)
	s.Restore([]indicator.Bar{{Start: t0, Open: 1, High: 1, Low: 1, Close: 1}})
	if _, done := s.apply(5, t0.Add(20*time.Second)); done {
		t.Fatal("closed a candle")
	}
	if _, ok := s.Open(); ok {
		t.Error("a tick inside an already closed interval opened a candle")
	}
	s.apply(5, t0.Add(time.Minute))
	if o, ok := s.Open(); !ok || o.Start != t0.Add(time.Minute) {
		t.Errorf("open = %+v,%v", o, ok)
	}
}

func TestBookEvictsOldestTouchedIdleFirst(t *testing.T) {
	b := NewBook(2)
	b.Pin("RULE", time.Time{})
	b.Get("A", time.Time{})
	b.Get("B", time.Time{})
	b.Get("A", time.Time{}) // A is now newer than B
	_, ev := b.Get("C", time.Time{})
	if !slices.Equal(ev, []string{"B"}) {
		t.Fatalf("evicted %v, want [B]", ev)
	}
	if b.Len() != 3 { // RULE, A, C
		t.Errorf("len = %d, want 3", b.Len())
	}
	_, ev = b.Get("D", time.Time{})
	if !slices.Equal(ev, []string{"A"}) {
		t.Fatalf("evicted %v, want [A]", ev)
	}
}

func TestBookNeverEvictsPinned(t *testing.T) {
	b := NewBook(0)
	b.Pin("P1", time.Time{})
	b.Pin("P1", time.Time{}) // two rules
	for _, n := range []string{"A", "B", "C"} {
		b.Get(n, time.Time{})
	}
	if b.Len() != 2 { // P1 and the last one made, which is kept
		t.Fatalf("len = %d, want 2", b.Len())
	}
	// C was only spared as the newest; with one rule left P1 stays and C goes.
	if ev := b.Unpin("P1"); !slices.Equal(ev, []string{"C"}) || b.Len() != 1 {
		t.Fatalf("evicted %v with a rule left, len %d", ev, b.Len())
	}
	// The last rule goes: P1 is idle now and the bound is 0.
	if ev := b.Unpin("P1"); !slices.Equal(ev, []string{"P1"}) || b.Len() != 0 {
		t.Fatalf("evicted %v, len %d", ev, b.Len())
	}
}

func TestBookKeepsStateOfPinnedSymbolAcrossGets(t *testing.T) {
	b := NewBook(1)
	s, _ := b.Pin("P", time.Time{})
	s.Track(Min1)
	for i := range 20 {
		b.Get(string(rune('a'+i)), time.Time{})
	}
	again, _ := b.Get("P", time.Time{})
	if again != s {
		t.Error("pinned symbol was replaced")
	}
	if _, ok := again.Series(Min1); !ok {
		t.Error("tracked series lost")
	}
}

func apply(t *testing.T, sym *Symbol, tk Tick) []Candle {
	t.Helper()
	c, err := sym.Apply(tk)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRestoreKeepsBarsForLargerPeriodThanDefault(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	live := NewSymbol("BTC/USD", time.Time{})
	ls := live.Track(Min1)
	lf := &fakeSMA{n: 200}
	ls.Attach("sma", lf, 200) // retention 2000
	ts := t0
	for range 2600 {
		ts = ts.Add(time.Minute)
		apply(t, live, Tick{Symbol: "BTC/USD", Price: rng.Float64() * 100, TS: ts})
	}
	stored := ls.Bars()
	if len(stored) != 2000 {
		t.Fatalf("stored %d bars, want 2000", len(stored))
	}
	restored := NewSeries("BTC/USD", Min1)
	restored.Restore(stored)
	if n := len(restored.Bars()); n != 2000 {
		t.Fatalf("Restore kept %d bars, want 2000", n)
	}
	rf := &fakeSMA{n: 200}
	restored.Attach("sma", rf, 200)
	lv, _ := lf.Value("sma")
	if rv, ok := rf.Value("sma"); !ok || rv != lv {
		t.Errorf("restored sma = %v,%v, live %v", rv, ok, lv)
	}
	// More than the hard cap is cut to it.
	big := NewSeries("BTC/USD", Min1)
	big.Restore(make([]indicator.Bar, MaxRetention+10))
	if n := len(big.Bars()); n != MaxRetention {
		t.Errorf("kept %d, want %d", n, MaxRetention)
	}
}

func TestRestartMidIntervalContinuesOpenCandle(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	var ticks []Tick
	ts := t0
	for range 400 {
		ts = ts.Add(time.Duration(rng.Intn(25)) * time.Second)
		ticks = append(ticks, Tick{Symbol: "BTC/USD", Price: math.Round(rng.Float64()*10000) / 100, TS: ts})
	}
	for _, cut := range []int{50, 123, 399} {
		before := NewSymbol("BTC/USD", time.Time{})
		bs := before.Track(Min1)
		for _, tk := range ticks[:cut] {
			apply(t, before, tk)
		}
		open, ok := bs.Open()
		if !ok {
			t.Fatal("no open candle")
		}
		// Restart: restore closed bars and the open candle, then keep ticking.
		after := NewSymbol("BTC/USD", ticks[cut-1].TS)
		as := after.Track(Min1)
		as.Restore(bs.Bars())
		as.RestoreOpen(open)
		f := &fakeSMA{n: 3}
		as.Attach("sma", f, 3)
		var got []indicator.Bar
		got = append(got, bs.Bars()...)
		for _, tk := range ticks[cut:] {
			for _, c := range apply(t, after, tk) {
				got = append(got, c.Bar)
			}
		}
		if want := naiveBars(ticks, Min1); !slices.Equal(got, want) {
			t.Fatalf("cut %d: bars after restart differ from recomputation (%d vs %d)", cut, len(got), len(want))
		}
		want := &fakeSMA{n: 3}
		for _, b := range naiveBars(ticks, Min1) {
			want.Update(b)
		}
		wv, _ := want.Value("sma")
		if gv, _ := f.Value("sma"); gv != wv {
			t.Errorf("cut %d: sma %v, want %v", cut, gv, wv)
		}
	}
}

func TestPinOnFullBookEvictsNobodyNeedlessly(t *testing.T) {
	b := NewBook(1)
	b.Get("A", time.Time{}) // one idle: at the bound
	_, ev := b.Pin("P", time.Time{})
	if len(ev) != 0 || b.Len() != 2 {
		t.Fatalf("pin of a new symbol evicted %v, len %d", ev, b.Len())
	}
	if _, ok := b.items["A"]; !ok {
		t.Fatal("idle A was evicted by a pin")
	}
}

func TestUnpinReturnsEvictedNames(t *testing.T) {
	b := NewBook(0)
	b.Pin("P", time.Time{})
	b.Get("A", time.Time{}) // spared as the newest
	if ev := b.Unpin("P"); !slices.Equal(ev, []string{"P", "A"}) {
		t.Fatalf("Unpin evicted %v, want [P A]", ev)
	}
}

func TestIntervalOffsetShiftsGrid(t *testing.T) {
	iv := Interval{Name: "1h", Dur: time.Hour, Offset: 30 * time.Minute}
	ts := time.Date(2026, 12, 12, 9, 10, 0, 0, time.UTC)
	if got, want := iv.Start(ts), time.Date(2026, 12, 12, 8, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("start = %v, want %v", got, want)
	}
	if got, want := iv.Start(ts.Add(30*time.Minute)), time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("start = %v, want %v", got, want)
	}
}

func TestTrimAfterRestoreKeepsRetention(t *testing.T) {
	s := NewSeries("BTC/USD", Min1)
	bars := make([]indicator.Bar, 1200)
	for i := range bars {
		bars[i] = indicator.Bar{Start: t0.Add(time.Duration(i) * time.Minute), Close: float64(i)}
	}
	s.Restore(bars)
	f := &fakeSMA{n: 3}
	s.Attach("sma", f, 60) // retention 600
	if f.count != 1200 {
		t.Fatalf("Attach replayed %d bars, want every stored one", f.count)
	}
	s.Trim()
	got := s.Bars()
	if len(got) != 600 || !got[0].Start.Equal(bars[600].Start) {
		t.Fatalf("kept %d bars from %v, want the last 600", len(got), got[0].Start)
	}
}

// correctionSymbol has closed 1min candles 09:00–09:09 and 5min candles 09:00
// and 09:05 (closes 1..10 per minute), an open 1h candle and the open candles
// of 09:10, plus a fake sma on each series.
func correctionSymbol(t *testing.T) *Symbol {
	t.Helper()
	sym := NewSymbol("BTC/USD", time.Time{})
	for _, iv := range Intervals() {
		sym.Track(iv).Attach("sma", &fakeSMA{n: 2}, 2)
	}
	for m := range 11 {
		apply(t, sym, tick(m*60, float64(m+1)))
	}
	return sym
}

func TestCorrectSetsCloseOfClosedCandles(t *testing.T) {
	sym := correctionSymbol(t)
	// 09:09 ends the 1min candle and the 5min candle of 09:05; the 1h candle is open.
	got := sym.Correct(tick(9*60, 20))
	want := []Candle{
		{Symbol: "BTC/USD", Interval: "1min", Bar: indicator.Bar{Start: t0.Add(9 * time.Minute), Open: 10, High: 20, Low: 10, Close: 20}},
		{Symbol: "BTC/USD", Interval: "5min", Bar: indicator.Bar{Start: t0.Add(5 * time.Minute), Open: 6, High: 20, Low: 6, Close: 20}},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("corrected %+v, want %+v", got, want)
	}
	s1, _ := sym.Series(Min1)
	if b := s1.Bars(); b[9] != want[0].Bar {
		t.Fatalf("1min bar %+v", b[9])
	}
	s5, _ := sym.Series(Min5)
	if b := s5.Bars(); b[1] != want[1].Bar {
		t.Fatalf("5min bar %+v", b[1])
	}
	h, _ := sym.Series(Hour1)
	if open, _ := h.Open(); open.Close != 11 || open.High != 11 {
		t.Fatalf("open 1h candle changed: %+v", open)
	}
	// A lower price widens the low.
	got = sym.Correct(tick(3*60, 0.5))
	if len(got) != 1 || got[0].Bar.Low != 0.5 || got[0].Bar.Close != 0.5 || got[0].Bar.High != 4 {
		t.Fatalf("corrected %+v", got)
	}
	// The last tick stays: a tick of the current minute is still in order.
	if _, err := sym.Apply(tick(10*60+5, 12)); err != nil {
		t.Fatal(err)
	}
}

func TestCorrectChangesOnlyEndedClosedKeptCandles(t *testing.T) {
	sym := correctionSymbol(t)
	// 09:07 does not end the 5min candle: only the 1min one.
	if got := sym.Correct(tick(7*60, 30)); len(got) != 1 || got[0].Interval != "1min" {
		t.Fatalf("corrected %+v", got)
	}
	// A minute with no candle changes nothing.
	if got := sym.Correct(tick(-60, 30)); got != nil {
		t.Fatalf("corrected %+v", got)
	}
	// The open candles (09:10) are never corrected.
	if got := sym.Correct(tick(10*60, 30)); got != nil {
		t.Fatalf("open candle corrected %+v", got)
	}
	sym.Untrack(Min1)
	if got := sym.Correct(tick(7*60, 30)); got != nil {
		t.Fatalf("untracked 1min corrected %+v", got)
	}
}

// TestMergeFoldsAPIBarsByStart: bars before the cut are closed and merged by
// start (never twice); an older API bar replaces the local one cut by the gap; a
// bar built from ticks since the gap keeps its close and takes the API's open,
// high and low; the open candle only borrows the API's open, high and low.
func TestMergeFoldsAPIBarsByStart(t *testing.T) {
	m := func(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }
	b := func(min int, o, h, l, c float64) indicator.Bar {
		return indicator.Bar{Start: m(min), Open: o, High: h, Low: l, Close: c}
	}
	s := NewSeries("X", Min1)
	s.Restore([]indicator.Bar{b(0, 1, 1, 1, 1), b(1, 2, 2, 2, 2), b(2, 3, 3, 3, 3)}) // 2 was cut by the gap
	s.RestoreOpen(b(5, 6, 6, 6, 6))                                                  // the gap ends in minute 5
	s.apply(7, m(6))                                                                 // closes 5, opens 6
	s.apply(8, m(7))                                                                 // closes 6, opens 7
	api := []indicator.Bar{
		b(1, 20, 20, 20, 20), b(2, 30, 35, 25, 31), b(3, 4, 4, 4, 4), b(4, 5, 5, 5, 5),
		b(5, 50, 60, 1, 55), // built locally since the gap: keeps the local close 6
		b(6, 70, 71, 69, 70),
		b(7, 9, 99, 0.5, 9), // the open candle's interval: not closed
		b(8, 1, 1, 1, 1),    // newer still (wall clock ahead of the feed)
	}
	s.Merge(Min1, api, m(7), m(5))
	want := []indicator.Bar{
		b(0, 1, 1, 1, 1), b(1, 20, 20, 20, 20), b(2, 30, 35, 25, 31), b(3, 4, 4, 4, 4), b(4, 5, 5, 5, 5),
		b(5, 50, 60, 1, 6), b(6, 70, 71, 7, 7),
	}
	if got := s.Bars(); !slices.Equal(got, want) {
		t.Fatalf("bars\n%v\nwant\n%v", got, want)
	}
	if open, _ := s.Open(); open != b(7, 9, 99, 0.5, 8) {
		t.Fatalf("open %+v", open)
	}
}

// TestMergeMovesToTheAPIGrid: 1h bars of an exchange that opens at :30 shift the
// grid; local bars off it go and the open candle starts at the cut.
func TestMergeMovesToTheAPIGrid(t *testing.T) {
	h := func(hh, mm int) time.Time { return time.Date(2026, 12, 12, hh, mm, 0, 0, time.UTC) }
	s := NewSeries("AAPL", Hour1)
	s.apply(10, h(14, 10))
	s.apply(11, h(15, 40)) // closes 14:00 on the UTC grid
	iv := Hour1
	iv.Offset = 30 * time.Minute
	api := []indicator.Bar{{Start: h(13, 30), Close: 1}, {Start: h(14, 30), Close: 2}, {Start: h(15, 30), Open: 3, High: 12, Low: 3, Close: 4}}
	s.Merge(iv, api, iv.Start(h(15, 40)), iv.Start(h(14, 10)))
	if got := s.Bars(); len(got) != 2 || !got[0].Start.Equal(h(13, 30)) || !got[1].Start.Equal(h(14, 30)) {
		t.Fatalf("bars %+v", got)
	}
	if open, _ := s.Open(); !open.Start.Equal(h(15, 30)) || open.Open != 3 || open.High != 12 || open.Close != 11 {
		t.Fatalf("open %+v", open)
	}
	if c, ok := s.apply(12, h(16, 31)); !ok || !c.Bar.Start.Equal(h(15, 30)) || s.Interval().Offset != 30*time.Minute {
		t.Fatalf("close on the new grid: %+v %v", c, ok)
	}
}
