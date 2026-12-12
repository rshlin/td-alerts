package cli

import (
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/caarlos0/env/v11"

	clustersvc "td-alerts/app/cluster/service"
	"td-alerts/app/platform/secret"
	"td-alerts/app/server"
)

// Config is the whole application's configuration, read only from the environment. Every module
// owns its part, declared in its wire_<module>.go and read with the module's prefix.
type Config struct {
	LogLevel slog.Level `env:"LOG_LEVEL" envDefault:"info"`

	// DBPath is the SQLite file shared by every module.
	DBPath string `env:"DB_PATH" envDefault:"var/td-alerts.db"`
	// DatabaseURL, when set, is the Postgres database every module uses instead of DBPath.
	DatabaseURL secret.Secret `env:"DATABASE_URL"`
	// DatabaseMaxConns caps the Postgres connection pool.
	DatabaseMaxConns int `env:"DATABASE_MAX_CONNS" envDefault:"10"`

	// InstanceID names this instance in the cluster and in X-Forwarded-By; default the hostname.
	InstanceID string `env:"INSTANCE_ID"`
	// Cluster holds the CLUSTER_* settings (HEARTBEAT, LEASE_TTL, ADVERTISE_URL, REPLICAS, RESYNC);
	// they apply with Postgres only.
	Cluster clustersvc.Config `envPrefix:"CLUSTER_"`

	HTTP       server.Config    `envPrefix:"HTTP_"`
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
	if cfg.InstanceID == "" {
		cfg.InstanceID, _ = os.Hostname()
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
	if c.DatabaseMaxConns < 1 {
		errs = append(errs, errors.New("DATABASE_MAX_CONNS must be at least 1"))
	}
	errs = append(errs, c.validateCluster())
	for _, part := range []any{c.HTTP, c.Stream, c.Feed, c.MarketData, c.Daily, c.News} {
		if v, ok := part.(validator); ok {
			errs = append(errs, v.Validate())
		}
	}
	return errors.Join(errs...)
}
