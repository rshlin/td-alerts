package domain

import (
	"errors"
	"fmt"
	"math"
)

// Mode says which side changes fire a rule.
type Mode uint8

const (
	CrossAny Mode = iota
	CrossUp
	CrossDown
	IsAbove
	IsBelow
)

// Rearm says when a rule may fire again.
type Rearm uint8

const (
	Once Rearm = iota
	Every
	Cooldown
)

// Rule is immutable once it has been sent to a shard.
type Rule struct {
	ID, Owner string
	OwnerIdx  uint32 // Owner interned by the journal
	Version   uint32
	Symbol    string // ASCII upper case; "*" = every symbol
	Series    SeriesSpec
	Mode      Mode
	Level     float64
	Rearm     Rearm
	Cooldown  int64 // ns of event time, for Rearm == Cooldown
}

// Validate checks the owner, the symbol and the numeric fields. It does not check
// that Mode, Rearm, Series.Kind and Series.Base are declared constants. The error
// starts with the name of the offending field. tsResolution is the step of the
// feed's timestamps in ns: a shorter window or cooldown cannot be observed.
func (r *Rule) Validate(tsResolution int64) error {
	shortest := max(tsResolution, 1)
	switch {
	case r.Owner == "":
		return errors.New("owner: must not be empty")
	case r.Symbol == "":
		return errors.New("symbol: must not be empty")
	case math.IsNaN(r.Level) || math.IsInf(r.Level, 0):
		return errors.New("level: must be finite")
	case r.Rearm == Cooldown && r.Cooldown < shortest:
		return fmt.Errorf("cooldown: must be at least %d ns, the timestamp resolution", shortest)
	}
	switch r.Series.Kind {
	case KindSMA, KindEMA:
		if r.Series.N <= 0 {
			return errors.New("n: must be positive")
		}
	case KindPctChange, KindVolumeSum:
		if r.Series.Window < shortest {
			return fmt.Errorf("window: must be at least %d ns, the timestamp resolution", shortest)
		}
	}
	return nil
}
