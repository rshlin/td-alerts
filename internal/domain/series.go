package domain

import "fmt"

// SeriesKind names the function that turns a symbol's ticks into rule values.
type SeriesKind uint8

const (
	KindLast SeriesKind = iota
	KindPctChange
	KindSMA
	KindEMA
	KindVolumeSum

	kindCount // must stay the last one
)

// BaseKind selects the reference price of KindPctChange.
type BaseKind uint8

const (
	BaseMin BaseKind = iota
	BaseMax
	BaseFirst
	BaseExact

	baseCount // must stay the last one
)

// SeriesSpec identifies a series within a symbol. Rules with equal specs share
// one series, so fields the kind does not use must be zero.
type SeriesSpec struct {
	Kind   SeriesKind
	Base   BaseKind // KindPctChange
	N      int32    // KindSMA, KindEMA: number of ticks
	Window int64    // KindPctChange, KindVolumeSum: ns
}

// Series is the state of one series of one symbol. Update must be called with
// every tick of the symbol in arrival order. The caller passes t.TS already set to
// the symbol clock (docs/semantics.md, rule 3), so it never decreases; this holds
// for replayed ticks too.
type Series interface {
	// Update returns ok=false when there is no value yet. A value is always finite.
	Update(t *Tick) (v float64, ok bool)
}

var seriesKinds = map[SeriesKind]func(SeriesSpec) (Series, error){}

// RegisterSeries makes kind available to NewSeries. Call it only from init:
// the registry is read without a lock.
func RegisterSeries(kind SeriesKind, create func(SeriesSpec) (Series, error)) {
	seriesKinds[kind] = create
}

// NewSeries creates an empty series.
func NewSeries(s SeriesSpec) (Series, error) {
	create, ok := seriesKinds[s.Kind]
	if !ok {
		return nil, fmt.Errorf("series: kind %d is not registered", s.Kind)
	}
	return create(s)
}

func init() {
	RegisterSeries(KindLast, func(SeriesSpec) (Series, error) { return lastSeries{}, nil })
}

type lastSeries struct{}

func (lastSeries) Update(t *Tick) (float64, bool) { return t.Price, true }
