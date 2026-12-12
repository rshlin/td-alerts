package domain

import (
	"slices"
	"strings"
)

// Names has the names of an enum in requests and alerts, indexed by value.
type Names[T ~uint8] []string

var (
	KindNames = Names[SeriesKind]{
		KindLast:      "last",
		KindPctChange: "pct_change",
		KindSMA:       "sma",
		KindEMA:       "ema",
		KindVolumeSum: "volume_sum",
	}
	BaseNames = Names[BaseKind]{
		BaseMin:   "min",
		BaseMax:   "max",
		BaseFirst: "first",
		BaseExact: "exact",
	}
	OpNames = Names[PairOp]{
		Diff:  "diff",
		Ratio: "ratio",
	}
	ModeNames = Names[Mode]{
		CrossAny:  "crosses",
		CrossUp:   "crosses_up",
		CrossDown: "crosses_down",
		IsAbove:   "is_above",
		IsBelow:   "is_below",
	}
	RearmNames = Names[Rearm]{
		Once:     "once",
		Every:    "every",
		Cooldown: "cooldown",
	}
)

// Of returns "" for a value without a name.
func (n Names[T]) Of(v T) string {
	if int(v) < len(n) {
		return n[v]
	}
	return ""
}

// Parse is the reverse of Of. A value without a name cannot be had from it.
func (n Names[T]) Parse(name string) (v T, ok bool) {
	i := slices.Index(n, name)
	if i < 0 || name == "" {
		return 0, false
	}
	return T(i), true
}

// String lists the names.
func (n Names[T]) String() string { return strings.Join(n, ", ") }
