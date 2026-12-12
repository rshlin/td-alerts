package cli

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/caarlos0/env/v11"

	"td-alerts/app/server"
)

// Config is the whole application's configuration, read only from the environment. Every module
// owns its part, declared in its wire_<module>.go and read with the module's prefix.
type Config struct {
	LogLevel slog.Level `env:"LOG_LEVEL" envDefault:"info"`

	// DBPath is the SQLite file shared by every module.
	DBPath string `env:"DB_PATH" envDefault:"var/td-alerts.db"`

	HTTP       server.Config    `envPrefix:"HTTP_"`
	Rules      rulesConfig      `envPrefix:"RULES_"`
	Alerts     alertsConfig     `envPrefix:"ALERTS_"`
	Stream     streamConfig     `envPrefix:"STREAM_"`
	MarketData marketDataConfig `envPrefix:"TWELVEDATA_"`
	// Feed is the live WebSocket feed; its variables carry their full TWELVEDATA_WS_* names.
	Feed  feedConfig
	Daily dailyConfig `envPrefix:"DAILY_"`
	News  newsConfig  `envPrefix:"NEWS_"`
}

// loadConfig parses environ (the process environment when nil) and validates the result,
// returning every error at once.
func loadConfig(environ map[string]string) (Config, error) {
	cfg, err := env.ParseAsWithOptions[Config](env.Options{Environment: environ})
	if err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	return cfg, nil
}

// Validate checks every part that has a Validate method and joins their errors.
func (c Config) Validate() error {
	type validator interface{ Validate() error }
	var errs []error
	for _, part := range []any{c.HTTP, c.Rules, c.Alerts, c.Stream, c.Feed, c.MarketData, c.Daily, c.News} {
		if v, ok := part.(validator); ok {
			errs = append(errs, v.Validate())
		}
	}
	return errors.Join(errs...)
}
