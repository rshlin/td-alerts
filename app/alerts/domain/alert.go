// Package domain holds the alert: one firing of a rule for one symbol.
package domain

import (
	"time"

	"td-alerts/app/condition"
)

// Alert is one firing of a rule for one symbol. It is immutable once stored.
type Alert struct {
	ID     string
	UserID string
	RuleID string
	Symbol string
	// TriggeredAt is the time of the tick or candle that fired the rule.
	TriggeredAt time.Time
	// DetectedAt is when the engine saw it, kept to the microsecond: the API filters
	// by it with `since`.
	DetectedAt time.Time
	// Values are the present operand values at the firing step.
	Values map[condition.OperandKey]float64
	// Text are the values that are not numbers, such as the id and title of the news item that
	// fired a news rule. They share the API's values object with Values, so their keys must not be
	// operand keys.
	Text map[string]string
}
