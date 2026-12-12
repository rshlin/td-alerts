package service

import (
	"context"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/marketdata/domain"
)

// Test-only helpers of the daily cache and the call service.

// DailySeries returns the last days closed daily candles of symbol, oldest first. The open bar of today
// is never included. A symbol the API does not know has no candles.
func (d *Daily) DailySeries(ctx context.Context, symbol string, days int, prio domain.Priority) ([]indicator.Bar, error) {
	bars, _, err := d.series(ctx, symbol, days, 0, prio)
	if err != nil {
		return nil, err
	}
	return bars[max(0, len(bars)-days):], nil
}

// Load returns the values of keys at the close of the latest closed candle of symbol dated on or before
// asOf (the zero asOf means the latest closed candle), at the daily priority. When there is no such candle,
// price and indicators are absent and fields still carry their value.
func (d *Daily) Load(ctx context.Context, symbol string, keys []condition.OperandKey, asOf time.Time) (condition.Frame, error) {
	days := 1
	if !asOf.IsZero() {
		days = max(1, int(d.now().Sub(asOf)/(24*time.Hour))+2)
	}
	frames, empty, err := d.frames(ctx, symbol, keys, days, domain.Daily)
	if err != nil {
		return nil, err
	}
	for i := len(frames) - 1; i >= 0; i-- {
		if asOf.IsZero() || !frames[i].Date.After(asOf) {
			return frames[i].Frame, nil
		}
	}
	return empty, nil
}

// Waiters is the number of callers waiting on the in-flight call of the request, 0 if none.
func (s *Service) Waiters(req domain.Request) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.flights[req.Key()]; ok {
		return f.waiters
	}
	return 0
}
