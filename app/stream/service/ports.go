// Package service is the stream engine: it applies ticks to candles, indicators
// and rules and commits what changed.
package service

import (
	"context"

	"td-alerts/app/stream/domain"
)

// Store persists a Step atomically: alerts, rule states, symbol states and bars
// either all become visible or none does.
type Store interface {
	Commit(ctx context.Context, step domain.Step) error
}
