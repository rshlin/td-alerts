// Package service checks daily rules on closed daily candles and runs backtests.
package service

import (
	"context"

	"td-alerts/app/condition"
)

// Source loads the daily operand values of a symbol: one Frame with a value for
// every requested key. A value that cannot be known yet is condition.Unknown; an
// error means the whole load failed.
type Source interface {
	Load(ctx context.Context, symbol string, keys []condition.OperandKey) (condition.Frame, error)
}
