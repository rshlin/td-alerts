package service

import (
	"time"

	"td-alerts/app/marketdata/domain"
)

// Expires is when the cached daily series of symbol is due for a refetch: until then no new closed
// candle can appear for it, so a daily rule on symbol has nothing new to check. The zero time means
// nothing is cached (never loaded, swept, or the API has no data for symbol).
func (d *Daily) Expires(symbol string) time.Time {
	key := domain.Request{Endpoint: "time_series", Params: map[string]string{"symbol": symbol, "interval": dailyInterval}}.Key()
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tables[key].expires
}
