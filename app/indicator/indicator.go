// Package indicator holds the technical indicators of the core: the bar they are
// computed from, the interface every local indicator implements and the catalog of
// indicators the Twelve Data API knows. It uses the standard library only.
package indicator

import "time"

// Bar is one closed candle of a series. Start is the beginning of its interval.
type Bar struct {
	Start time.Time
	Open  float64
	High  float64
	Low   float64
	Close float64
}

// Indicator is an incremental indicator over closed bars of one series.
type Indicator interface {
	// Update adds the next closed bar.
	Update(bar Bar)
	// Value returns the named output (an API output name such as "macd_signal");
	// false while the output has no value yet or the name is unknown.
	Value(output string) (float64, bool)
	// Ready reports whether every output has a value.
	Ready() bool
}
