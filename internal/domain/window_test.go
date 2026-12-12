package domain

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"td-alerts/internal/race"
)

const ms = int64(time.Millisecond)

func newSeries(tb testing.TB, spec SeriesSpec) Series {
	tb.Helper()
	s, err := NewSeries(spec)
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

// clockedTick is a tick with the symbol clock at its arrival.
type clockedTick struct {
	Tick
	now int64
}

func randomTicks(rng *rand.Rand, n int) []clockedTick {
	now, volume := 1_700_000_000_000*ms, 0.0
	ticks := make([]clockedTick, n)
	for i := range ticks {
		ts := now
		switch p := rng.IntN(100); {
		case p < 35: // the same timestamp again
		case p < 50:
			ts -= rng.Int64N(500) * ms
		case p < 97:
			ts += (1 + rng.Int64N(30)) * ms
		default:
			ts += (1 + rng.Int64N(10_000)) * ms
		}
		if i == 0 {
			now = ts
		}
		now = max(now, ts)
		t := Tick{TS: ts, Price: 100 + float64(rng.IntN(200))/100}
		if rng.IntN(4) > 0 {
			if volume += rng.Float64() * 1000; rng.IntN(50) == 0 {
				volume = rng.Float64() * 10
			}
			t.Flags, t.DayVolume = FlagVolume, volume
		}
		ticks[i] = clockedTick{t, now}
	}
	return ticks
}

// recompute derives the value at the last tick of history from all of history.
func recompute(spec SeriesSpec, history []clockedTick) (float64, bool) {
	last := history[len(history)-1]
	start := last.now - spec.Window
	switch spec.Kind {
	case KindPctChange:
		base, found := 0.0, false
		for _, t := range history {
			inWindow := t.now > start
			switch {
			case inWindow == (spec.Base == BaseExact):
			case !found, spec.Base == BaseExact:
				base, found = t.Price, true
			case spec.Base == BaseMin:
				base = min(base, t.Price)
			case spec.Base == BaseMax:
				base = max(base, t.Price)
			}
		}
		return (last.Price - base) / base * 100, found
	case KindSMA:
		sum, first := 0.0, len(history)-int(spec.N)
		for _, t := range history[max(first, 0):] {
			sum += t.Price
		}
		return sum / float64(spec.N), first >= 0
	case KindEMA:
		alpha := 2 / (float64(spec.N) + 1)
		sum, weight := 0.0, 1.0
		for i := len(history) - 1; i > 0; i-- {
			sum += alpha * weight * history[i].Price
			weight *= 1 - alpha
		}
		return sum + weight*history[0].Price, len(history) >= int(spec.N)
	case KindVolumeSum:
		sum, prev := 0.0, -1.0
		for _, t := range history {
			if t.Flags&FlagVolume == 0 {
				continue
			}
			delta := t.DayVolume - prev
			if delta < 0 {
				delta = t.DayVolume
			}
			if prev >= 0 && t.now > start {
				sum += delta
			}
			prev = t.DayVolume
		}
		return sum, last.Flags&FlagVolume != 0
	}
	panic("no reference for this kind")
}

func TestWindowsMatchRecompute(t *testing.T) {
	specs := make([]SeriesSpec, 0, 21)
	for _, window := range []int64{ms, 100 * ms, 2000 * ms} {
		specs = append(specs, SeriesSpec{Kind: KindVolumeSum, Window: window})
		for _, base := range []BaseKind{BaseMin, BaseMax, BaseFirst, BaseExact} {
			specs = append(specs, SeriesSpec{Kind: KindPctChange, Base: base, Window: window})
		}
	}
	for _, n := range []int32{1, 2, 37} {
		specs = append(specs, SeriesSpec{Kind: KindSMA, N: n}, SeriesSpec{Kind: KindEMA, N: n})
	}

	for _, spec := range specs {
		t.Run(fmt.Sprintf("%+v", spec), func(t *testing.T) {
			tolerance := 1e-9
			if spec.Kind == KindPctChange {
				tolerance = 0
			}
			for seed := range uint64(20) {
				ticks := randomTicks(rand.New(rand.NewPCG(seed, 0)), 600)
				s := newSeries(t, spec)
				for i := range ticks {
					got, ok := s.Update(&ticks[i].Tick)
					want, wantOK := recompute(spec, ticks[:i+1])
					if ok != wantOK || ok && math.Abs(got-want) > tolerance*math.Abs(want) {
						t.Fatalf("seed %d, tick %d: got %v, %v, want %v, %v", seed, i, got, ok, want, wantOK)
					}
				}
			}
		})
	}
}

func TestVolumeDayReset(t *testing.T) {
	s := newSeries(t, SeriesSpec{Kind: KindVolumeSum, Window: 10 * ms})
	for i, step := range []struct {
		at, volume, want float64
	}{
		{0, 5000, 0}, // the reference only
		{1, 5200, 200},
		{2, 30, 230}, // a new day
		{3, 50, 250},
		{11, 50, 50}, // the 200 left the window
		{13, 50, 0},
	} {
		tick := Tick{TS: int64(step.at) * ms, DayVolume: step.volume, Flags: FlagVolume}
		if got, ok := s.Update(&tick); !ok || got != step.want {
			t.Errorf("step %d: got %v, %v, want %v", i, got, ok, step.want)
		}
	}
}

func TestNoValueInsteadOfNonFinite(t *testing.T) {
	const huge = math.MaxFloat64
	tests := []struct {
		name   string
		spec   SeriesSpec
		prices []float64 // one per ms; the last one must have a value again
		silent int       // index of the tick without a value
	}{
		{"zero base", SeriesSpec{Kind: KindPctChange, Base: BaseFirst, Window: 2 * ms}, []float64{0, 1, 2}, 1},
		{"pct_change overflow", SeriesSpec{Kind: KindPctChange, Base: BaseMin, Window: 2 * ms}, []float64{1e-9, huge, huge}, 1},
		{"sma overflow", SeriesSpec{Kind: KindSMA, N: 2}, []float64{huge, huge, 1, 1}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSeries(t, tt.spec)
			var v float64
			var ok bool
			for i, price := range tt.prices {
				v, ok = s.Update(&Tick{TS: int64(i) * ms, Price: price})
				if i == tt.silent && ok {
					t.Errorf("tick %d: got %v, want no value", i, v)
				}
			}
			if !ok || math.IsInf(v, 0) || math.IsNaN(v) {
				t.Errorf("last tick: got %v, %v, want a finite value", v, ok)
			}
		})
	}
}

func TestNewSeriesRejectsUnworkableSpecs(t *testing.T) {
	for _, spec := range []SeriesSpec{
		{Kind: KindSMA},
		{Kind: KindEMA, N: -1},
		{Kind: KindVolumeSum},
		{Kind: KindPctChange, Window: -1},
		{Kind: KindPctChange, Window: ms, Base: BaseExact + 1},
	} {
		if _, err := NewSeries(spec); err == nil {
			t.Errorf("%+v accepted", spec)
		}
	}
}

// Both runs of cycle feed equally many ticks, so a series that kept more than
// one bucket per timestamp, or expired ones, would have to grow in the second.
func TestWindowDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	const window = 1000 * ms
	for _, spec := range []SeriesSpec{
		{Kind: KindPctChange, Base: BaseMin, Window: window},
		{Kind: KindPctChange, Base: BaseMax, Window: window},
		{Kind: KindPctChange, Base: BaseFirst, Window: window},
		{Kind: KindPctChange, Base: BaseExact, Window: window},
		{Kind: KindSMA, N: 1000},
		{Kind: KindEMA, N: 1000},
		{Kind: KindVolumeSum, Window: window},
	} {
		for _, perTimestamp := range []int{1, 50_000} {
			t.Run(fmt.Sprintf("%+v/%d", spec, perTimestamp), func(t *testing.T) {
				s := newSeries(t, spec)
				tick, i := Tick{Flags: FlagVolume}, 0
				cycle := func() {
					for range 50_000 {
						tick.TS = int64(i/perTimestamp) * ms
						tick.Price = float64(1 + i%97)
						tick.DayVolume++
						s.Update(&tick)
						i++
					}
				}
				if n := testing.AllocsPerRun(1, cycle); n != 0 {
					t.Errorf("%v allocations, want 0", n)
				}
			})
		}
	}
}

func BenchmarkWindow(b *testing.B) {
	const interval = 10 * ms
	rng := rand.New(rand.NewPCG(1, 2))
	var prices [4096]float64
	for i := range prices {
		prices[i] = 100 + rng.Float64()
	}
	for _, series := range []struct {
		name string
		spec SeriesSpec
	}{
		{"pct_min", SeriesSpec{Kind: KindPctChange, Base: BaseMin}},
		{"pct_first", SeriesSpec{Kind: KindPctChange, Base: BaseFirst}},
		{"pct_exact", SeriesSpec{Kind: KindPctChange, Base: BaseExact}},
		{"volume_sum", SeriesSpec{Kind: KindVolumeSum}},
		{"sma", SeriesSpec{Kind: KindSMA}},
	} {
		for _, window := range []time.Duration{time.Minute, time.Hour} {
			b.Run(fmt.Sprintf("%s/%s", series.name, window), func(b *testing.B) {
				spec, ticks := series.spec, int64(window)/interval
				if spec.Kind == KindSMA {
					spec.N = int32(ticks)
				} else {
					spec.Window = int64(window)
				}
				s := newSeries(b, spec)
				tick, i := Tick{Flags: FlagVolume}, 0
				update := func() {
					tick.TS += interval
					tick.Price = prices[i%len(prices)]
					tick.DayVolume += tick.Price
					s.Update(&tick)
					i++
				}
				for range 2 * ticks {
					update()
				}
				b.ReportAllocs()
				for b.Loop() {
					update()
				}
			})
		}
	}
}
