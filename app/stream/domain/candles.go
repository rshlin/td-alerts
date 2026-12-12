package domain

import (
	"errors"
	"slices"
	"time"

	"td-alerts/app/indicator"
)

// Interval is a candle length. Candles are aligned to UTC, so 1h starts on the
// hour, unless Offset shifts the grid (warm-up sets it from the API bars).
type Interval struct {
	Name string
	Dur  time.Duration
	// Offset shifts the grid; zero means aligned to UTC.
	Offset time.Duration
}

// The intervals the stream builds.
var (
	Min1  = Interval{Name: "1min", Dur: time.Minute}
	Min5  = Interval{Name: "5min", Dur: 5 * time.Minute}
	Hour1 = Interval{Name: "1h", Dur: time.Hour}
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
func (iv Interval) Start(ts time.Time) time.Time {
	return ts.UTC().Add(-iv.Offset).Truncate(iv.Dur).Add(iv.Offset)
}

// Retention bounds, in closed bars per series.
const (
	MinRetention = 500
	MaxRetention = indicator.MaxBars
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

// Restore replaces the closed bars with stored ones, oldest first. Indicators
// attached already (the engine attaches the rules' indicators before it restores
// the bars) are not touched and have not seen these bars: Attach them again,
// which replays the bars, then call Trim. A candle already open is kept. Only
// MaxRetention is applied here, because the retention of the indicators is set
// by the Attach calls that follow.
func (s *Series) Restore(bars []indicator.Bar) {
	s.bars = slices.Clone(bars)
	if extra := len(s.bars) - MaxRetention; extra > 0 {
		s.bars = slices.Delete(s.bars, 0, extra)
	}
}

// RestoreOpen sets the candle that was open when the engine stopped, so ticks
// of the same interval continue it. Call it after Restore.
func (s *Series) RestoreOpen(bar indicator.Bar) {
	s.open, s.hasOpen = bar, true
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

// Len returns the number of closed bars.
func (s *Series) Len() int { return len(s.bars) }

// Open returns the candle being built, if any.
func (s *Series) Open() (indicator.Bar, bool) { return s.open, s.hasOpen }

// Interval returns the interval of the series, with its grid offset.
func (s *Series) Interval() Interval { return s.iv }

// Retention is the number of closed bars the series keeps: max(500, 10 x the
// largest period of the attached indicators), at most 5000.
func (s *Series) Retention() int {
	p := 0
	for _, a := range s.inds {
		p = max(p, a.period)
	}
	return Retention(p)
}

// Merge folds bars from the API into the series after a gap (warm-up); api is
// oldest first. iv is the series' interval with the grid offset of the API bars;
// a changed offset drops the local closed bars off the new grid and moves the
// open candle to cut.
//
// cut is the start of the interval of the last tick received since the gap: an
// API bar that starts before it is closed, the others are still open and are not
// added. The API bar with the open candle's start only lends it its open and
// widens its high and low; the close stays the last tick.
//
// fresh is the start of the first candle built from ticks since the gap. A closed
// API bar from fresh on meets a local candle built from ticks: it keeps the local
// close (the last tick of its interval) and takes the API's open, high and low
// where they reach further. An older API bar replaces the local one, which may be
// cut by the gap. Local closed bars the API does not have stay. The attached
// indicators are not updated: the caller re-attaches them, then calls Trim.
func (s *Series) Merge(iv Interval, api []indicator.Bar, cut, fresh time.Time) {
	if iv.Offset != s.iv.Offset && s.hasOpen {
		s.open.Start = cut
	}
	s.iv = iv
	byStart := make(map[int64]indicator.Bar, len(s.bars)+len(api))
	for _, b := range s.bars {
		if b.Start.Before(cut) && b.Start.Equal(iv.Start(b.Start)) {
			byStart[b.Start.UnixNano()] = b
		}
	}
	for _, a := range api {
		if !a.Start.Before(cut) {
			if s.hasOpen && a.Start.Equal(s.open.Start) {
				s.open.Open = a.Open
				s.open.High, s.open.Low = max(s.open.High, a.High), min(s.open.Low, a.Low)
			}
			continue
		}
		k := a.Start.UnixNano()
		if l, ok := byStart[k]; ok && !a.Start.Before(fresh) {
			a.High, a.Low, a.Close = max(a.High, l.High), min(a.Low, l.Low), l.Close
		}
		byStart[k] = a
	}
	s.bars = s.bars[:0]
	for _, b := range byStart {
		s.bars = append(s.bars, b)
	}
	slices.SortFunc(s.bars, func(a, b indicator.Bar) int { return a.Start.Compare(b.Start) })
}

// Trim drops the oldest closed bars beyond the retention of the attached
// indicators. A close trims on its own; Restore leaves it to the caller, which
// calls it after Attach so the indicators replay every stored bar while memory
// keeps what a series that never stopped keeps.
func (s *Series) Trim() {
	if extra := len(s.bars) - s.Retention(); extra > 0 {
		s.bars = slices.Delete(s.bars, 0, extra)
	}
}

// correct sets the close of the closed candle that ends with the minute of ts,
// and widens its high and low to include price. A candle that ts's minute does
// not end, the open candle, and a candle no longer kept are not changed. The
// attached indicators are not updated: the caller recomputes them.
func (s *Series) correct(price float64, ts time.Time) (Candle, bool) {
	start := s.iv.Start(ts)
	if !Min1.Start(ts).Add(time.Minute).Equal(start.Add(s.iv.Dur)) {
		return Candle{}, false
	}
	i, found := slices.BinarySearchFunc(s.bars, start, func(b indicator.Bar, t time.Time) int { return b.Start.Compare(t) })
	if !found {
		return Candle{}, false
	}
	b := &s.bars[i]
	b.Close, b.High, b.Low = price, max(b.High, price), min(b.Low, price)
	return Candle{Symbol: s.symbol, Interval: s.iv.Name, Bar: *b}, true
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
	s.Trim()
	s.begin(start, price)
	return Candle{Symbol: s.symbol, Interval: s.iv.Name, Bar: closed}, true
}

func (s *Series) begin(start time.Time, price float64) {
	s.open = indicator.Bar{Start: start, Open: price, High: price, Low: price, Close: price}
	s.hasOpen = true
}

// Symbol holds the tracked series of one symbol and the order of its ticks.
type Symbol struct {
	name    string
	last    time.Time
	hasLast bool
	series  map[string]*Series
}

// NewSymbol returns a symbol with no series. last, when not zero, is the
// timestamp of the last known tick, restored from storage.
func NewSymbol(name string, last time.Time) *Symbol {
	return &Symbol{name: name, last: last, hasLast: !last.IsZero(), series: map[string]*Series{}}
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
	if y.hasLast && t.TS.Before(y.last) {
		return nil, ErrOutOfOrder
	}
	y.last, y.hasLast = t.TS, true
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

// Correct applies a correction from the feed: a price for a minute older than
// the minute of the symbol's last tick, which is that minute's final price. The
// closed 1min candle of the minute gets it as its close, and so does a closed
// 5min or 1h candle whose last minute it is; their high and low widen to include
// it. An open candle, a candle no longer kept and an untracked interval are not
// changed. The last tick and the indicators stay as they are: the caller
// recomputes the indicators of the returned candles' series (Attach replays the
// corrected bars). The candles are ordered by interval length; none means the
// correction changed nothing.
func (y *Symbol) Correct(t Tick) []Candle {
	var out []Candle
	for _, iv := range Intervals() {
		if s, ok := y.series[iv.Name]; ok {
			if c, done := s.correct(t.Price, t.TS); done {
				out = append(out, c)
			}
		}
	}
	return out
}
