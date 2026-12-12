// Package worker is the engine's client of the Twelve Data WebSocket price stream.
package worker

import (
	"errors"
	"fmt"
	"net/url"
	"time"
)

// Config is the typed configuration of the feed; the fields are read from the
// environment by app/cli (caarlos0/env tags) and every one has a default.
type Config struct {
	URL            string        `env:"TWELVEDATA_WS_URL" envDefault:"wss://ws.twelvedata.com/v1/quotes/price"`
	Heartbeat      time.Duration `env:"TWELVEDATA_WS_HEARTBEAT" envDefault:"10s"`
	Silence        time.Duration `env:"TWELVEDATA_WS_SILENCE" envDefault:"30s"`
	BackoffMin     time.Duration `env:"TWELVEDATA_WS_BACKOFF_MIN" envDefault:"1s"`
	BackoffMax     time.Duration `env:"TWELVEDATA_WS_BACKOFF_MAX" envDefault:"15s"`
	ReconcileEvery time.Duration `env:"TWELVEDATA_WS_RECONCILE" envDefault:"1s"`
	LimitRetry     time.Duration `env:"TWELVEDATA_WS_LIMIT_RETRY" envDefault:"5s"`
	MaxSymbols     int           `env:"TWELVEDATA_WS_MAX_SYMBOLS" envDefault:"500"`
}

// DefaultConfig returns the documented defaults, for code that does not use env.
func DefaultConfig() Config {
	return Config{
		URL:            "wss://ws.twelvedata.com/v1/quotes/price",
		Heartbeat:      10 * time.Second,
		Silence:        30 * time.Second,
		BackoffMin:     time.Second,
		BackoffMax:     15 * time.Second,
		ReconcileEvery: time.Second,
		LimitRetry:     5 * time.Second,
		MaxSymbols:     500,
	}
}

// Validate returns every problem of the configuration at once.
func (c Config) Validate() error {
	var errs []error
	if u, err := url.Parse(c.URL); err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
		errs = append(errs, fmt.Errorf("TWELVEDATA_WS_URL %q must be a ws:// or wss:// URL", c.URL))
	}
	for name, d := range map[string]time.Duration{
		"TWELVEDATA_WS_HEARTBEAT": c.Heartbeat, "TWELVEDATA_WS_SILENCE": c.Silence,
		"TWELVEDATA_WS_BACKOFF_MIN": c.BackoffMin, "TWELVEDATA_WS_BACKOFF_MAX": c.BackoffMax,
		"TWELVEDATA_WS_RECONCILE": c.ReconcileEvery, "TWELVEDATA_WS_LIMIT_RETRY": c.LimitRetry,
	} {
		if d <= 0 {
			errs = append(errs, fmt.Errorf("%s must be positive", name))
		}
	}
	if c.BackoffMax < c.BackoffMin {
		errs = append(errs, errors.New("TWELVEDATA_WS_BACKOFF_MAX must not be below TWELVEDATA_WS_BACKOFF_MIN"))
	}
	if c.Silence <= c.Heartbeat {
		errs = append(errs, errors.New("TWELVEDATA_WS_SILENCE must exceed TWELVEDATA_WS_HEARTBEAT"))
	}
	if c.MaxSymbols <= 0 {
		errs = append(errs, errors.New("TWELVEDATA_WS_MAX_SYMBOLS must be positive"))
	}
	return errors.Join(errs...)
}
