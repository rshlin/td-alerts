// Package domain holds the ticks and candles of the stream and the step the
// stream engine commits after processing ticks.
package domain

import (
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/domain"
)

// Tick is one price update of a symbol.
type Tick struct {
	Symbol string
	Price  float64
	// TS is the time of the tick as the source gives it.
	TS time.Time
	// ReceivedAt is when the engine got it.
	ReceivedAt time.Time
}

// SymbolState is the last tick of a symbol, the previous step of its rules.
type SymbolState struct {
	Symbol    string
	LastTick  time.Time
	LastPrice float64
}

// Candle is a bar of one symbol and interval: a closed one, or the open candle
// being built. Stores upsert candles by start, so the newest stored candle of a
// series is always its open one.
type Candle struct {
	Symbol   string
	Interval string
	Bar      indicator.Bar
}

// SeriesKey names the candles of one symbol and interval.
type SeriesKey struct {
	Symbol   string
	Interval string
}

// Step is everything one batch of ticks changed. It is written in one transaction,
// in this order: Evict, Rewrite, then Alerts, RuleStates, Symbols and Bars, then
// Forget.
type Step struct {
	// Evict lists symbols dropped from memory (idle symbols: EVAL: ones, and
	// live ones whose last rule was deleted): their last tick and all their
	// bars are deleted first, so a symbol evicted and recreated in the same step
	// keeps only the new rows.
	Evict []string
	// Rewrite lists series whose stored bars are all deleted before the Bars are
	// written: the step carries their whole history (a warm-up merged the API's
	// bars, possibly on another grid).
	Rewrite    []SeriesKey
	Alerts     []alerts.Alert
	RuleStates []rules.RuleState
	Symbols    []SymbolState
	Bars       []Candle
	// Forget lists symbols whose last tick is erased, for example a live symbol on
	// unsubscribe, so that no crossing is computed across the gap. It is applied
	// after Symbols.
	Forget []string
}
