package service

import (
	"errors"
	"time"
)

// Config is the typed configuration of the stream module; app/cli reads it from
// the environment with the STREAM_ prefix (caarlos0/env tags) and every field
// has a default.
type Config struct {
	// MaxIdleSymbols bounds the symbols without rules whose candles are kept,
	// in practice EVAL: symbols; the one touched longest ago is evicted first.
	MaxIdleSymbols int `env:"MAX_IDLE_SYMBOLS" envDefault:"1000"`
	// FlushInterval is how often the last ticks and open candles of live symbols
	// without a rule transition are written. Transitions and eval ticks are
	// written at once.
	FlushInterval time.Duration `env:"FLUSH_INTERVAL" envDefault:"1s"`
}

// DefaultConfig returns the documented defaults, for code that does not use env.
func DefaultConfig() Config { return Config{MaxIdleSymbols: 1000, FlushInterval: time.Second} }

// Validate returns every problem of the configuration at once.
func (c Config) Validate() error {
	var errs []error
	if c.MaxIdleSymbols < 0 {
		errs = append(errs, errors.New("STREAM_MAX_IDLE_SYMBOLS must not be negative"))
	}
	if c.FlushInterval <= 0 {
		errs = append(errs, errors.New("STREAM_FLUSH_INTERVAL must be positive"))
	}
	return errors.Join(errs...)
}
