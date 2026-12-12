package domain

import (
	"errors"
	"slices"
	"time"

	"td-alerts/app/indicator"
)

// Interval is a candle length. Candles are aligned to UTC, so 1h starts on the
// hour.
type Interval struct {
	Name string
	Dur  time.Duration
}

// The intervals the stream builds.
var (
	Min1  = Interval{"1min", time.Minute}
	Min5  = Interval{"5min", 5 * time.Minute}
	Hour1 = Interval{"1h", time.Hour}
)

// Intervals lists every supported interval.
func Intervals() []Interval { return []Interval{Min1, Min5, Hour1} }

// ParseInterval returns the interval with the given API name.
func ParseInterval(name string) (Interval, bool) {
	for _, iv := range Intervals() {
		if iv.Name == name {
			return iv, true
		}
	}
	return Interval{}, false
}

// Start returns the beginning, in UTC, of the interval that contains ts.
func (iv Interval) Start(ts time.Time) time.Time { return ts.UTC().Truncate(iv.Dur) }

// Retention bounds, in closed bars per series.
const (
	MinRetention = 500
	MaxRetention = 5000
)

// ErrOutOfOrder is returned for a tick older than the previous tick of its symbol.
// Equal timestamps are allowed.
var ErrOutOfOrder = errors.New("tick is older than the previous tick of the symbol")

// Retention is the number of closed bars kept for the largest indicator period:
// max(500, 10 x period), at most 5000.
func Retention(maxPeriod int) int {
	return min(max(MinRetention, 10*maxPeriod), MaxRetention)
}

type attached struct {
	ind    indicator.Indicator
	period int
}

// Series builds the candles of one (symbol, interval) from ticks, keeps the
// closed bars and feeds the attached indicators with each bar once.
type Series struct {
	symbol string
	iv     Interval
	bars   []indicator.Bar
	inds   map[string]attached

	open    indicator.Bar
	hasOpen bool
}

// NewSeries returns an empty series.
func NewSeries(symbol string, iv Interval) *Series {
	return &Series{symbol: symbol, iv: iv, inds: map[string]attached{}}
}

// Restore loads stored closed bars, oldest first, into an empty series. The
// attached indicators are not touched; attach them afterwards.
func (s *Series) Restore(bars []indicator.Bar) {
	s.bars = slices.Clone(bars)
	s.trim()
}

// Attach registers an indicator under key and replays the retained bars into it,
// so that it equals one that has seen every bar live. period is the largest
// period the indicator uses and sizes the retention. An existing key is replaced.
func (s *Series) Attach(key string, ind indicator.Indicator, period int) {
	for _, b := range s.bars {
		ind.Update(b)
	}
	s.inds[key] = attached{ind: ind, period: period}
}

// Detach removes an indicator. The bars are trimmed on the next close.
func (s *Series) Detach(key string) { delete(s.inds, key) }

// Indicator returns the attached indicator.
func (s *Series) Indicator(key string) (indicator.Indicator, bool) {
	a, ok := s.inds[key]
	return a.ind, ok
}

// Bars returns a copy of the retained closed bars, oldest first.
func (s *Series) Bars() []indicator.Bar { return slices.Clone(s.bars) }

// Open returns the candle being built, if any.
func (s *Series) Open() (indicator.Bar, bool) { return s.open, s.hasOpen }

func (s *Series) retention() int {
	p := 0
	for _, a := range s.inds {
		p = max(p, a.period)
	}
	return Retention(p)
}

func (s *Series) trim() {
	if extra := len(s.bars) - s.retention(); extra > 0 {
		s.bars = slices.Delete(s.bars, 0, extra)
	}
}

// apply adds a tick and returns the candle it closed, if any. The caller has
// checked the order of ticks. A tick that belongs to an interval already closed
// (possible only after Restore) is ignored.
func (s *Series) apply(price float64, ts time.Time) (Candle, bool) {
	start := s.iv.Start(ts)
	if !s.hasOpen {
		if n := len(s.bars); n > 0 && !start.After(s.bars[n-1].Start) {
			return Candle{}, false
		}
		s.begin(start, price)
		return Candle{}, false
	}
	if start.Equal(s.open.Start) {
		s.open.High = max(s.open.High, price)
		s.open.Low = min(s.open.Low, price)
		s.open.Close = price
		return Candle{}, false
	}
	// A later interval: the open candle closes first, then the indicators see it.
	closed := s.open
	s.bars = append(s.bars, closed)
	for _, a := range s.inds {
		a.ind.Update(closed)
	}
	s.trim()
	s.begin(start, price)
	return Candle{Symbol: s.symbol, Interval: s.iv.Name, Bar: closed}, true
}

func (s *Series) begin(start time.Time, price float64) {
	s.open = indicator.Bar{Start: start, Open: price, High: price, Low: price, Close: price}
	s.hasOpen = true
}

// Symbol holds the tracked series of one symbol and the order of its ticks.
type Symbol struct {
	name   string
	last   time.Time
	hasLas bool
	series map[string]*Series
}

// NewSymbol returns a symbol with no series. last, when not zero, is the
// timestamp of the last known tick, restored from storage.
func NewSymbol(name string, last time.Time) *Symbol {
	return &Symbol{name: name, last: last, hasLas: !last.IsZero(), series: map[string]*Series{}}
}

// Name returns the symbol.
func (y *Symbol) Name() string { return y.name }

// Track returns the series of the interval, creating it when missing.
func (y *Symbol) Track(iv Interval) *Series {
	s, ok := y.series[iv.Name]
	if !ok {
		s = NewSeries(y.name, iv)
		y.series[iv.Name] = s
	}
	return s
}

// Series returns the series of the interval if it is tracked.
func (y *Symbol) Series(iv Interval) (*Series, bool) {
	s, ok := y.series[iv.Name]
	return s, ok
}

// Untrack drops the series of the interval.
func (y *Symbol) Untrack(iv Interval) { delete(y.series, iv.Name) }

// Apply processes a tick: it rejects ts older than the previous tick, closes the
// candles of every tracked interval that the tick passes and feeds their
// indicators. The caller then checks the rules. Closed candles are ordered by
// interval length.
func (y *Symbol) Apply(t Tick) ([]Candle, error) {
	if y.hasLas && t.TS.Before(y.last) {
		return nil, ErrOutOfOrder
	}
	y.last, y.hasLas = t.TS, true
	var closed []Candle
	for _, iv := range Intervals() {
		if s, ok := y.series[iv.Name]; ok {
			if c, done := s.apply(t.Price, t.TS); done {
				closed = append(closed, c)
			}
		}
	}
	return closed, nil
}
