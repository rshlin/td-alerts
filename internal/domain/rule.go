package domain

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"time"
)

// Mode says which side changes fire a rule.
type Mode uint8

const (
	CrossAny Mode = iota
	CrossUp
	CrossDown
	IsAbove
	IsBelow

	modeCount // must stay the last one
)

// Rearm says when a rule may fire again.
type Rearm uint8

const (
	Once Rearm = iota
	Every
	Cooldown

	rearmCount // must stay the last one
)

// PairOp combines the two operands of a pair rule.
type PairOp uint8

const (
	Diff PairOp = iota
	Ratio

	opCount // must stay the last one
)

// PairSpec makes the value of a rule "Rule.Series on Rule.Symbol, Op, Other on
// OtherSymbol". Rule.Symbol is the primary symbol, OtherSymbol may be the same one.
type PairSpec struct {
	Op          PairOp
	OtherSymbol string // ASCII upper case, not "*"
	Other       SeriesSpec
}

// Condition must hold at the moment a rule would fire.
type Condition struct {
	Series SeriesSpec // on the symbol that the rule is evaluated on
	Above  bool       // the side of Level, see docs/semantics.md, rule 5
	Level  float64
}

// MaxConditions limits Rule.All.
const MaxConditions = 8

// Rule is immutable once it has been sent to a shard.
type Rule struct {
	ID, Owner string
	OwnerIdx  uint32 // Owner interned by the journal
	Version   uint32
	Symbol    string // ASCII upper case; "*" = every symbol, not with Pair
	Series    SeriesSpec
	Pair      *PairSpec // nil = the value is that of Series
	Mode      Mode
	Level     float64
	Rearm     Rearm
	Cooldown  int64 // ns of event time, for Rearm == Cooldown
	All       []Condition
}

// AllSeries yields the specs of all series that r needs.
func (r *Rule) AllSeries() iter.Seq[SeriesSpec] {
	return func(yield func(SeriesSpec) bool) {
		if !yield(r.Series) || r.Pair != nil && !yield(r.Pair.Other) {
			return
		}
		for i := range r.All {
			if !yield(r.All[i].Series) {
				return
			}
		}
	}
}

// Limits is what Validate checks the lengths of a rule against.
type Limits struct {
	// TSResolution is the step of the feed's timestamps in ns: a shorter window or
	// cooldown cannot be observed.
	TSResolution int64
	// A series keeps up to N ticks or those of its Window, on each of its symbols.
	MaxSeriesN int   // 0 = no limit
	MaxWindow  int64 // ns, 0 = no limit
}

// Validate checks that r can be evaluated and rendered. The error starts with the name of
// the offending field.
func (r *Rule) Validate(limits Limits) error {
	shortest := max(limits.TSResolution, 1)
	switch {
	case r.Owner == "":
		return errors.New("owner: must not be empty")
	case r.Symbol == "":
		return errors.New("symbol: must not be empty")
	case math.IsNaN(r.Level) || math.IsInf(r.Level, 0):
		return errors.New("level: must be finite")
	case !r.Mode.Known():
		return unknown("mode", ModeNames, r.Mode)
	case RearmNames.Of(r.Rearm) == "":
		return unknown("rearm", RearmNames, r.Rearm)
	case r.Rearm == Cooldown && r.Cooldown < shortest:
		return fmt.Errorf("cooldown: must be at least %d ns, the timestamp resolution", shortest)
	}
	if err := r.Series.validate("series", &limits); err != nil {
		return err
	}
	if r.Pair != nil {
		switch {
		case r.Symbol == anySymbol:
			return errors.New("symbol: a pair needs one symbol, not a wildcard")
		case r.Pair.OtherSymbol == "":
			return errors.New("pair.symbol: must not be empty")
		case r.Pair.OtherSymbol == anySymbol:
			return errors.New("pair.symbol: a pair needs one symbol, not a wildcard")
		case OpNames.Of(r.Pair.Op) == "":
			return unknown("pair.op", OpNames, r.Pair.Op)
		}
		if err := r.Pair.Other.validate("pair.series", &limits); err != nil {
			return err
		}
	}
	if len(r.All) > MaxConditions {
		return fmt.Errorf("all: more than %d conditions", MaxConditions)
	}
	for i := range r.All {
		c := &r.All[i]
		if math.IsNaN(c.Level) || math.IsInf(c.Level, 0) {
			return fmt.Errorf("all[%d].level: must be finite", i)
		}
		if err := c.Series.validate(fmt.Sprintf("all[%d].series", i), &limits); err != nil {
			return err
		}
	}
	return nil
}

// unknown is the error for a value that has no name or that nothing implements.
func unknown[T ~uint8](field string, names Names[T], v T) error {
	return fmt.Errorf("%s: %d (%q) is not implemented", field, v, names.Of(v))
}

func (s *SeriesSpec) validate(field string, limits *Limits) error {
	if KindNames.Of(s.Kind) == "" || seriesKinds[s.Kind] == nil {
		return unknown(field+".kind", KindNames, s.Kind)
	}
	if BaseNames.Of(s.Base) == "" {
		return unknown(field+".base", BaseNames, s.Base)
	}
	switch s.Kind {
	case KindSMA, KindEMA:
		if s.N <= 0 {
			return fmt.Errorf("%s.n: must be positive", field)
		}
		if limits.MaxSeriesN > 0 && int(s.N) > limits.MaxSeriesN {
			return fmt.Errorf("%s.n: must be at most %d (MAX_SERIES_N)", field, limits.MaxSeriesN)
		}
	case KindPctChange, KindVolumeSum:
		if shortest := max(limits.TSResolution, 1); s.Window < shortest {
			return fmt.Errorf("%s.window: must be at least %d ns, the timestamp resolution", field, shortest)
		}
		if limits.MaxWindow > 0 && s.Window > limits.MaxWindow {
			return fmt.Errorf("%s.window: must be at most %v (MAX_WINDOW)", field, time.Duration(limits.MaxWindow))
		}
	}
	return nil
}
