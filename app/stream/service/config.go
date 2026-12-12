package service

import "errors"

// Config is the typed configuration of the stream engine; app/cli reads it from
// the environment (caarlos0/env tags) and every field has a default.
type Config struct {
	// MaxIdleSymbols bounds the symbols without rules whose candles are kept,
	// in practice EVAL: symbols; the one touched longest ago is evicted first.
	MaxIdleSymbols int `env:"STREAM_MAX_IDLE_SYMBOLS" envDefault:"1000"`
}

// DefaultConfig returns the documented defaults, for code that does not use env.
func DefaultConfig() Config { return Config{MaxIdleSymbols: 1000} }

// Validate returns every problem of the configuration at once.
func (c Config) Validate() error {
	var errs []error
	if c.MaxIdleSymbols < 0 {
		errs = append(errs, errors.New("STREAM_MAX_IDLE_SYMBOLS must not be negative"))
	}
	return errors.Join(errs...)
}
