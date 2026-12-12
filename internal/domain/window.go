package domain

import (
	"fmt"
	"math"
)

func init() {
	RegisterSeries(KindPctChange, newPctChange)
	RegisterSeries(KindSMA, newSMA)
	RegisterSeries(KindEMA, newEMA)
	RegisterSeries(KindVolumeSum, newVolumeSum)
}

// window is the length of the interval (now-window, now], where now is the
// current Tick.TS. The caller sets TS to the symbol clock, so it never decreases.
type window int64

func newWindow(s SeriesSpec) (window, error) {
	if s.Window <= 0 {
		return 0, fmt.Errorf("series: window %d ns is not positive", s.Window)
	}
	return window(s.Window), nil
}

// expired reports whether ts <= now has left the window. The unsigned
// difference is exact even where the signed one overflows.
func (w window) expired(ts, now int64) bool { return uint64(now-ts) >= uint64(w) }

func finite(v float64) (float64, bool) {
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

type pricePoint struct {
	ts    int64
	price float64
}

// pctChange keeps at most one point per timestamp: for BaseMin and BaseMax a
// monotonic deque whose head is the extreme, for BaseFirst the first price of
// each timestamp, for BaseExact the last one.
type pctChange struct {
	window
	base    BaseKind
	points  ring[pricePoint]
	left    float64 // price of the last point that left the window
	hasLeft bool
}

func newPctChange(s SeriesSpec) (Series, error) {
	if s.Base > BaseExact {
		return nil, fmt.Errorf("series: unknown base %d", s.Base)
	}
	w, err := newWindow(s)
	if err != nil {
		return nil, err
	}
	return &pctChange{window: w, base: s.Base}, nil
}

func (s *pctChange) Update(t *Tick) (float64, bool) {
	for !s.points.empty() {
		p := s.points.at(s.points.head)
		if !s.expired(p.ts, t.TS) {
			break
		}
		s.left, s.hasLeft = p.price, true
		s.points.head++
	}
	s.add(t.TS, t.Price)

	base := s.left
	if s.base != BaseExact {
		base = s.points.at(s.points.head).price
	} else if !s.hasLeft {
		return 0, false
	}
	return finite((t.Price - base) / base * 100)
}

func (s *pctChange) add(ts int64, price float64) {
	for !s.points.empty() {
		last := s.points.at(s.points.tail - 1)
		if s.base == BaseMin && last.price >= price || s.base == BaseMax && last.price <= price {
			s.points.tail--
			continue
		}
		if last.ts == ts {
			if s.base == BaseExact {
				last.price = price
			}
			return
		}
		break
	}
	s.points.push(pricePoint{ts, price})
}

type sma struct {
	n      uint64
	prices sumQueue
}

func newSMA(s SeriesSpec) (Series, error) {
	if s.N <= 0 {
		return nil, fmt.Errorf("series: n %d is not positive", s.N)
	}
	return &sma{n: uint64(s.N)}, nil
}

func (s *sma) Update(t *Tick) (float64, bool) {
	if s.prices.tail-s.prices.head == s.n {
		s.prices.pop()
	}
	s.prices.push(t.Price)
	if s.prices.tail-s.prices.head < s.n {
		return 0, false
	}
	return finite(s.prices.sum().div(float64(s.n)))
}

type ema struct {
	n, seen int32 // seen stops at n
	alpha   float64
	value   float64
}

func newEMA(s SeriesSpec) (Series, error) {
	if s.N <= 0 {
		return nil, fmt.Errorf("series: n %d is not positive", s.N)
	}
	return &ema{n: s.N, alpha: 2 / (float64(s.N) + 1)}, nil
}

func (s *ema) Update(t *Tick) (float64, bool) {
	if s.seen == 0 || s.n == 1 { // with alpha 1 a rounded price-value could miss the price
		s.value = t.Price
	} else {
		// This form keeps a constant price exactly; alpha*price + (1-alpha)*value
		// does not. The conversion forbids a fused multiply-add, which would make
		// the result depend on the platform.
		s.value += float64(s.alpha * (t.Price - s.value))
	}
	if s.seen < s.n {
		s.seen++
	}
	if s.seen < s.n {
		return 0, false
	}
	return finite(s.value)
}

// lateVolume reports whether the day volume v is from a late tick: below the
// reference, but not so far that it starts a new day.
func lateVolume(v, reference float64) bool { return v < reference && v >= reference/2 }

// volumeSum keeps one bucket per timestamp at which volume was traded.
type volumeSum struct {
	window
	times   ring[int64] // TS of each bucket
	volumes sumQueue
	prev    float64 // reference day volume
	hasPrev bool
}

func newVolumeSum(s SeriesSpec) (Series, error) {
	w, err := newWindow(s)
	if err != nil {
		return nil, err
	}
	return &volumeSum{window: w}, nil
}

func (s *volumeSum) Update(t *Tick) (float64, bool) {
	if t.Flags&FlagVolume == 0 {
		return 0, false
	}
	for !s.times.empty() && s.expired(*s.times.at(s.times.head), t.TS) {
		s.times.head++
		s.volumes.pop()
	}

	delta := 0.0
	switch {
	case !s.hasPrev:
		s.prev, s.hasPrev = t.DayVolume, true
	case lateVolume(t.DayVolume, s.prev):
	case t.DayVolume < s.prev: // a new day
		delta, s.prev = t.DayVolume, t.DayVolume
	default:
		delta, s.prev = t.DayVolume-s.prev, t.DayVolume
	}

	if delta > 0 {
		// A bucket of the current timestamp was pushed after the last pop.
		if !s.times.empty() && *s.times.at(s.times.tail - 1) == t.TS {
			s.volumes.addToLast(delta)
		} else {
			s.times.push(t.TS)
			s.volumes.push(delta)
		}
	}
	return finite(s.volumes.sum().hi)
}
