// Package service checks daily rules on closed daily candles and runs backtests.
package service

import (
	"context"
	"time"

	"td-alerts/app/condition"
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	rulesdomain "td-alerts/app/rules/domain"
)

// Source loads the daily operand values of a symbol; *marketdata.Daily implements it. Keys of news
// are left out of the frames (news is not daily data). A value the API does not have is absent; an
// error means a request failed, never a false value.
type Source interface {
	// Load returns one Frame: the values at the close of the latest closed candle dated on or before
	// asOf (the zero asOf means the latest closed candle).
	Load(ctx context.Context, symbol string, keys []condition.OperandKey, asOf time.Time) (condition.Frame, error)
	// Frames returns one frame per closed candle for the last days candles, oldest first.
	Frames(ctx context.Context, symbol string, keys []condition.OperandKey, days int, prio mddomain.Priority) ([]marketdata.DailyFrame, error)
}

// Rules finds a rule of a user (the rules service); a rule of another user or an unknown id is an
// apperr.NotFound error.
type Rules interface {
	Get(ctx context.Context, userID, ruleID string) (rulesdomain.Rule, error)
}
