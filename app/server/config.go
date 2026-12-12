package server

import (
	"errors"
	"time"
)

// Config holds the HTTP settings, read from HTTP_* variables.
type Config struct {
	// Addr is the listen address (HTTP_ADDR).
	Addr string `env:"ADDR" envDefault:"127.0.0.1:10000"`
	// MaxBodyBytes caps a request body (HTTP_MAX_BODY_BYTES); larger bodies get 413.
	MaxBodyBytes int64 `env:"MAX_BODY_BYTES" envDefault:"1048576"`
	// ShutdownTimeout bounds the graceful shutdown (HTTP_SHUTDOWN_TIMEOUT).
	ShutdownTimeout time.Duration `env:"SHUTDOWN_TIMEOUT" envDefault:"10s"`
	// ForwardTimeout bounds a /eval/ticks request forwarded to the owner of the EVAL shard
	// (HTTP_FORWARD_TIMEOUT), from sending the request to reading the whole response.
	ForwardTimeout time.Duration `env:"FORWARD_TIMEOUT" envDefault:"10s"`
}

// Validate returns every problem with the settings at once.
func (c Config) Validate() error {
	var errs []error
	if c.Addr == "" {
		errs = append(errs, errors.New("HTTP_ADDR: must not be empty"))
	}
	if c.MaxBodyBytes <= 0 {
		errs = append(errs, errors.New("HTTP_MAX_BODY_BYTES: must be positive"))
	}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("HTTP_SHUTDOWN_TIMEOUT: must be positive"))
	}
	if c.ForwardTimeout <= 0 {
		errs = append(errs, errors.New("HTTP_FORWARD_TIMEOUT: must be positive"))
	}
	return errors.Join(errs...)
}
