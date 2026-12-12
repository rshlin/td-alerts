package service

import (
	"slices"
	"strings"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/stream/domain"
)

// warmState is a live pair warming up: its indicators are unknown until Merge.
type warmState struct {
	// gen identifies this warm-up, so the result of an older one is discarded.
	gen uint64
	// first is the timestamp of the first tick applied since the warm-up started
	// or the symbol resumed after a gap; its interval is the first local candle.
	first    time.Time
	hasFirst bool
}

// WarmPair is a live (symbol, interval) pair that warms up.
type WarmPair struct {
	Symbol   string
	Interval string
	// Gen identifies the warm-up; Merge discards bars fetched for an older one.
	Gen uint64
	// Ready is set once a tick arrived since the gap: only then can the API's
	// closed bars be told from its open one.
	Ready bool
	// Size is the number of bars to fetch: the series' retention,
	// max(500, 10 x the largest period), at most 5000.
	Size int
}

// MergeResult says what Merge did with the bars.
type MergeResult int

// The results of Merge.
const (
	// MergeDone: the bars were merged and the pair is warm.
	MergeDone MergeResult = iota + 1
	// MergeRetry: the bar before the first local candle is not settled (the API
	// may not have published it yet); ask again after WarmupRetry.
	MergeRetry
	// MergeWait: no tick since the gap yet; ask again once the pair is Ready.
	MergeWait
	// MergeStale: the pair is no longer needed or warms up again since; the bars
	// were discarded.
	MergeStale
)

// String names the result for logs.
func (r MergeResult) String() string {
	switch r {
	case MergeDone:
		return "done"
	case MergeRetry:
		return "retry"
	case MergeWait:
		return "wait"
	case MergeStale:
		return "stale"
	}
	return "unknown"
}

// WarmUps signals that the set of warming pairs or their readiness changed.
// The signal is coalesced: read Warming after each one.
func (e *Engine) WarmUps() <-chan struct{} { return e.warmCh }

func (e *Engine) signalWarmUp() {
	select {
	case e.warmCh <- struct{}{}:
	default:
	}
}

// startWarming marks a pair warming with a new generation; one that warms up
// already keeps its warm-up.
func (e *Engine) startWarming(k pairKey) {
	if _, ok := e.warming[k]; ok {
		return
	}
	e.warmGen++
	e.warming[k] = &warmState{gen: e.warmGen}
	e.signalWarmUp()
}

func (e *Engine) stopWarming(k pairKey) {
	if _, ok := e.warming[k]; ok {
		delete(e.warming, k)
		e.signalWarmUp()
	}
}

// Warming lists the pairs that warm up, ordered by symbol and interval length.
func (e *Engine) Warming() []WarmPair {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]WarmPair, 0, len(e.warming))
	for k, w := range e.warming {
		p := WarmPair{Symbol: k.symbol, Interval: k.interval, Gen: w.gen, Ready: w.hasFirst, Size: domain.MinRetention}
		if s, ok := e.syms[k.symbol]; ok {
			if iv, ok := domain.ParseInterval(k.interval); ok {
				if ser, ok := s.sym.Series(iv); ok {
					p.Size = ser.Retention()
				}
			}
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b WarmPair) int {
		if c := strings.Compare(a.Symbol, b.Symbol); c != 0 {
			return c
		}
		ia, _ := domain.ParseInterval(a.Interval)
		ib, _ := domain.ParseInterval(b.Interval)
		return int(ia.Dur - ib.Dur)
	})
	return out
}

// Resume tells the engine that the feed subscribed the symbols again (after a
// reconnect, a restart, or a lost and regained slot): there may be a gap since
// their last tick. On the next tick of each, every pair whose interval boundary
// the gap crossed starts warming before the tick is applied, so its stale candles
// never reach a rule. A pair that warms up already waits for that tick again: the
// first local candle is the one after the latest gap.
func (e *Engine) Resume(symbols []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range symbols {
		s, ok := e.syms[n]
		if !ok || s.eval {
			continue
		}
		s.resumed = true
		for iv := range s.ivs {
			if w, ok := e.warming[pairKey{n, iv}]; ok {
				w.hasFirst = false
			}
		}
	}
}

// gapCrossed runs before a live tick at ts is applied: on the first tick after
// Resume it starts warming the pairs whose current interval ts leaves, since the
// candles of the gap are missing.
func (e *Engine) gapCrossed(s *symState, ts time.Time) {
	if !s.resumed {
		return
	}
	s.resumed = false
	if !s.hasLast {
		return
	}
	for name := range s.ivs {
		iv, _ := domain.ParseInterval(name)
		ser, ok := s.sym.Series(iv)
		if !ok {
			continue
		}
		if g := ser.Interval(); !g.Start(ts).Equal(g.Start(s.last)) {
			e.startWarming(pairKey{s.name, name})
		}
	}
}

// firstTick records the first tick applied to the symbol's warming pairs since
// their warm-up started or the symbol resumed.
func (e *Engine) firstTick(s *symState, ts time.Time) {
	if s.eval {
		return
	}
	for name := range s.ivs {
		if w, ok := e.warming[pairKey{s.name, name}]; ok && !w.hasFirst {
			w.first, w.hasFirst = ts, true
			e.signalWarmUp()
		}
	}
}

// Merge ends the warm-up of p with bars from /time_series (oldest first, as
// the API has them) of a request sent at sent. Under the engine lock:
//   - bars for an older warm-up, or a pair no rule needs any more, are
//     discarded (MergeStale);
//   - without a tick since the gap nothing is merged (MergeWait): the API's open
//     bar is told from its closed ones by the interval of the last tick received
//     since the gap, never by the wall clock, because a new minute reaches the
//     feed up to 4 s late;
//   - the bar right before the first local candle must be settled: a minute bar
//     the API returned, any newer bar, or a successful answer to a request sent
//     WarmupSettle after that bar closed, which makes a missing bar a real hole.
//     A 5min or 1h bar the API returned is not enough by itself, since it is
//     built from the minutes published so far. Otherwise MergeRetry.
//
// Then the bars are merged by start (see domain.Series.Merge; the 1h grid offset
// comes from the API's bars), the indicators of the pair are rebuilt from them
// and the pair is warm. The returned Step rewrites the stored series; commit it.
func (e *Engine) Merge(p WarmPair, bars []indicator.Bar, sent time.Time) (MergeResult, domain.Step) {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := pairKey{p.Symbol, p.Interval}
	w, ok := e.warming[k]
	if !ok || w.gen != p.Gen {
		return MergeStale, domain.Step{}
	}
	s, ok := e.syms[p.Symbol]
	if !ok {
		return MergeStale, domain.Step{}
	}
	base, _ := domain.ParseInterval(p.Interval)
	ser, ok := s.sym.Series(base)
	if !ok {
		return MergeStale, domain.Step{}
	}
	if !w.hasFirst || !s.hasLast {
		return MergeWait, domain.Step{}
	}
	iv := ser.Interval()
	if n := len(bars); n > 0 {
		iv.Offset = bars[n-1].Start.Sub(bars[n-1].Start.Truncate(iv.Dur))
	}
	cut, first := iv.Start(s.last), iv.Start(w.first)
	if !e.settled(iv, bars, first, sent) {
		return MergeRetry, domain.Step{}
	}
	ser.Merge(iv, bars, cut, first)
	for _, u := range s.keys {
		if u.op.iv.Name == iv.Name {
			e.attach(ser, u.op)
		}
	}
	ser.Trim()
	e.stopWarming(k)

	step := domain.Step{Evict: e.drainEvict(), Rewrite: []domain.SeriesKey{{Symbol: p.Symbol, Interval: p.Interval}}}
	for _, b := range ser.Bars() {
		step.Bars = append(step.Bars, domain.Candle{Symbol: p.Symbol, Interval: p.Interval, Bar: b})
	}
	if b, open := ser.Open(); open {
		step.Bars = append(step.Bars, domain.Candle{Symbol: p.Symbol, Interval: p.Interval, Bar: b})
	}
	return MergeDone, step
}

// settled reports whether the API's answer covers the bar right before first,
// the first local candle.
func (e *Engine) settled(iv domain.Interval, bars []indicator.Bar, first, sent time.Time) bool {
	need := first.Add(-iv.Dur)
	for _, b := range bars {
		if b.Start.After(need) {
			return true
		}
		if b.Start.Equal(need) && iv.Dur == time.Minute {
			return true
		}
	}
	return !sent.Before(first.Add(e.settle))
}

// storedFrame is the symbol's step as stored: the last tick with the indicator
// values after the kept closed bars, also for pairs that warm up.
func (e *Engine) storedFrame(s *symState) condition.Frame {
	f := make(condition.Frame, len(s.keys)+1)
	f[priceKey] = condition.Of(s.price)
	for k, u := range s.keys {
		f[k] = e.computed(s, u.op)
	}
	return f
}
