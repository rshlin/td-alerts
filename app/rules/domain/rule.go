// Package domain holds rules, their per-symbol state and changes to the set of rules.
package domain

import (
	"encoding/json"
	"time"

	"td-alerts/app/condition"
)

// Class says which engine checks a rule.
type Class string

const (
	// ClassStream rules are checked on every tick of their symbols.
	ClassStream Class = "stream"
	// ClassDaily rules are checked on closed daily candles (and news).
	ClassDaily Class = "daily"
)

// Rule is a user's rule as created through the API. It is immutable.
type Rule struct {
	ID     string
	UserID string
	Name   string
	// Symbols are distinct, in the order the user gave them.
	Symbols []string
	// Condition is the validated condition JSON; the condition package parses it.
	Condition json.RawMessage
	Class     Class
	CreatedAt time.Time
}

// RuleState is the state of one rule on one symbol.
type RuleState struct {
	RuleID string
	Symbol string
	// Active is true after the condition became true and until it is false again;
	// the rule fires only on the transition to Active.
	Active bool
	// Held is the last complete step the rule keeps as its previous step while
	// the current one is incomplete (warm-up); nil when nothing is held.
	Held condition.Frame
	// LastStep marks the last step the rule has passed on this symbol, in the
	// format of the engine that owns it; empty before the first.
	LastStep string
}

// ChangeKind says what a Change does.
type ChangeKind uint8

const (
	// ChangeCreate adds Change.Rule.
	ChangeCreate ChangeKind = iota + 1
	// ChangeDelete removes Change.Rule; only its ID and UserID are used.
	ChangeDelete
)

// Change is the creation or deletion of one rule.
type Change struct {
	Kind ChangeKind
	Rule Rule
}
