package service

import (
	"errors"
	"time"
)

// Config is the typed configuration of the stream module; app/cli reads it from
// the environment with the STREAM_ prefix (caarlos0/env tags) and every field
// has a default.
type Config struct {
	// MaxIdleSymbols bounds the symbols without rules whose candles are kept:
	// EVAL: symbols, and live symbols whose last rule was deleted; the one
	// touched longest ago is evicted first.
	MaxIdleSymbols int `env:"MAX_IDLE_SYMBOLS" envDefault:"1000"`
	// FlushInterval is how often the last ticks and open candles of live symbols
	// without a rule transition are written. Transitions and eval ticks are
	// written at once.
	FlushInterval time.Duration `env:"FLUSH_INTERVAL" envDefault:"1s"`
	// WarmupRetry is how long warm-up waits before asking /time_series again for
	// a pair whose bar before the first local one is not settled yet, or after a
	// failed request.
	WarmupRetry time.Duration `env:"WARMUP_RETRY" envDefault:"15s"`
	// WarmupSettle is how long after a bar closes the API has surely published
	// it (it does within 20–56 s): a successful answer to a request sent this long
	// after the bar before the first local one closed proves a missing bar is a
	// real hole.
	WarmupSettle time.Duration `env:"WARMUP_SETTLE" envDefault:"60s"`
	// WarmupConcurrency bounds the warm-up requests in flight, including those
	// waiting for credits; first requests are sent before retries.
	WarmupConcurrency int `env:"WARMUP_CONCURRENCY" envDefault:"4"`
}

// DefaultConfig returns the documented defaults, for code that does not use env.
func DefaultConfig() Config {
	return Config{
		MaxIdleSymbols:    1000,
		FlushInterval:     time.Second,
		WarmupRetry:       15 * time.Second,
		WarmupSettle:      60 * time.Second,
		WarmupConcurrency: 4,
	}
}

// Validate returns every problem of the configuration at once.
func (c Config) Validate() error {
	var errs []error
	if c.MaxIdleSymbols < 0 {
		errs = append(errs, errors.New("STREAM_MAX_IDLE_SYMBOLS must not be negative"))
	}
	if c.FlushInterval <= 0 {
		errs = append(errs, errors.New("STREAM_FLUSH_INTERVAL must be positive"))
	}
	if c.WarmupRetry <= 0 {
		errs = append(errs, errors.New("STREAM_WARMUP_RETRY must be positive"))
	}
	if c.WarmupSettle <= 0 {
		errs = append(errs, errors.New("STREAM_WARMUP_SETTLE must be positive"))
	}
	if c.WarmupConcurrency < 1 {
		errs = append(errs, errors.New("STREAM_WARMUP_CONCURRENCY must be at least 1"))
	}
	return errors.Join(errs...)
}
