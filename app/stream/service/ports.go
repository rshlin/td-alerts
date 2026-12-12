// Package service is the stream engine: it applies ticks to candles, indicators
// and rules and commits what changed.
package service

import (
	"context"

	"td-alerts/app/stream/domain"
)

// Store persists a Step atomically: alerts, rule states, symbol states, bars and
// the deletion of the forgotten symbols' last ticks either all happen or none does.
// Alerts and rule states of rules that no longer exist are skipped.
type Store interface {
	Commit(ctx context.Context, step domain.Step) error
}
