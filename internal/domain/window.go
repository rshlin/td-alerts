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

// window is the interval (now-length, now] of the symbol clock.
type window struct{ now, length int64 }

func newWindow(s SeriesSpec) (window, error) {
	if s.Window <= 0 {
		return window{}, fmt.Errorf("series: window %d ns is not positive", s.Window)
	}
	return window{now: math.MinInt64, length: s.Window}, nil
}

func (w *window) advance(ts int64) { w.now = max(w.now, ts) }

// expired reports whether ts, an earlier value of the clock, has left the
// window. The unsigned difference is exact even where the signed one overflows.
func (w *window) expired(ts int64) bool { return uint64(w.now-ts) >= uint64(w.length) }

func finite(v float64) (float64, bool) {
	if math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

type pricePoint struct {
	ts    int64 // symbol clock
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
	s.advance(t.TS)
	for !s.points.empty() {
		p := s.points.at(s.points.head)
		if !s.expired(p.ts) {
			break
		}
		s.left, s.hasLeft = p.price, true
		s.points.head++
	}
	s.add(t.Price)

	base := s.left
	if s.base != BaseExact {
		base = s.points.at(s.points.head).price
	} else if !s.hasLeft {
		return 0, false
	}
	return finite((t.Price - base) / base * 100)
}

func (s *pctChange) add(price float64) {
	for !s.points.empty() {
		last := s.points.at(s.points.tail - 1)
		if s.base == BaseMin && last.price >= price || s.base == BaseMax && last.price <= price {
			s.points.tail--
			continue
		}
		if last.ts == s.now {
			if s.base == BaseExact {
				last.price = price
			}
			return
		}
		break
	}
	s.points.push(pricePoint{s.now, price})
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
	return finite(s.prices.sum() / float64(s.n))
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
	if s.seen == 0 {
		s.value = t.Price
	} else {
		// The conversions forbid a fused multiply-add, which would make the
		// result depend on the platform. A weighted mean cannot overflow the way
		// value + alpha*(price-value) can.
		s.value = float64(s.alpha*t.Price) + float64((1-s.alpha)*s.value)
	}
	if s.seen < s.n {
		s.seen++
	}
	if s.seen < s.n {
		return 0, false
	}
	return finite(s.value)
}

// volumeSum keeps one bucket per timestamp at which volume was traded.
type volumeSum struct {
	window
	times   ring[int64] // symbol clock of each bucket
	volumes sumQueue
	prev    float64 // last day volume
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
	s.advance(t.TS)
	if t.Flags&FlagVolume == 0 {
		return 0, false
	}
	for !s.times.empty() && s.expired(*s.times.at(s.times.head)) {
		s.times.head++
		s.volumes.pop()
	}

	delta := 0.0
	if s.hasPrev {
		delta = t.DayVolume - s.prev
	}
	if delta < 0 { // a new day
		delta = t.DayVolume
	}
	s.prev, s.hasPrev = t.DayVolume, true

	if delta > 0 {
		// A bucket of the current timestamp was pushed after the last pop.
		if !s.times.empty() && *s.times.at(s.times.tail - 1) == s.now {
			s.volumes.addToLast(delta)
		} else {
			s.times.push(s.now)
			s.volumes.push(delta)
		}
	}
	return finite(s.volumes.sum())
}
