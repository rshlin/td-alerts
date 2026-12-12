package cli

import (
	"errors"

	"td-alerts/app/marketdata/client"
	marketdata "td-alerts/app/marketdata/service"
)

// marketDataConfig holds the Twelve Data settings, read from TWELVEDATA_* variables: the REST client
// (REST_URL, API_KEY, HTTP_TIMEOUT) and the credit limiter (CREDITS_PER_MINUTE, BACKGROUND_RESERVE,
// MAX_ATTEMPTS, BACKOFF_BASE, BACKOFF_MAX, NO_DATA_TTL) and the daily candle and fundamentals cache
// (DAILY_SHORT_CACHE, DAILY_SHORT_RETRIES, DAILY_RECHECK, DAILY_SETTLE, FUNDAMENTALS_TTL).
type marketDataConfig struct {
	Client  client.Config
	Credits marketdata.Config
	Daily   marketdata.DailyConfig
}

// Validate checks the client, the limiter and the daily cache.
func (c marketDataConfig) Validate() error {
	return errors.Join(c.Client.Validate(), c.Credits.Validate(), c.Daily.Validate())
}

func wireMarketData(w *wiring) error {
	c, err := client.New(w.cfg.MarketData.Client, nil)
	if err != nil {
		return err
	}
	opts := marketdata.Options{}
	if w.metrics != nil {
		opts.Metrics = w.metrics
	}
	svc, err := marketdata.New(w.cfg.MarketData.Credits, c, opts)
	if err != nil {
		return err
	}
	w.marketData = svc
	w.dailyData, err = marketdata.NewDaily(svc, w.cfg.MarketData.Daily)
	return err
}
