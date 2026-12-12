package service

import (
	"errors"
	"time"
)

// Config is the typed configuration of the cluster module; app/cli reads it from the
// environment with the CLUSTER_ prefix (caarlos0/env tags). The instance id (INSTANCE_ID,
// default the hostname) is passed to New separately.
type Config struct {
	// Heartbeat is how often the instance heartbeats, reads the live set and renews,
	// takes and releases leases.
	Heartbeat time.Duration `env:"HEARTBEAT" envDefault:"2s"`
	// LeaseTTL is how long a heartbeat keeps a member live and a renewal keeps a lease.
	LeaseTTL time.Duration `env:"LEASE_TTL" envDefault:"10s"`
	// AdvertiseURL is where the other instances reach this one, e.g.
	// http://$(POD_NAME).td-alerts-headless:10000; required with more than one replica.
	AdvertiseURL string `env:"ADVERTISE_URL"`
	// Replicas is the number of instances; each uses CREDITS_PER_MINUTE / Replicas.
	Replicas int `env:"REPLICAS" envDefault:"1"`
	// Resync is how often the wanted set is read again from the stored rules, besides
	// RefreshWanted calls on rule changes.
	Resync time.Duration `env:"RESYNC" envDefault:"30s"`
}

// DefaultConfig returns the documented defaults, for code that does not use env.
func DefaultConfig() Config {
	return Config{Heartbeat: 2 * time.Second, LeaseTTL: 10 * time.Second, Replicas: 1, Resync: 30 * time.Second}
}

// Validate returns every problem of the configuration at once.
func (c Config) Validate() error {
	var errs []error
	if c.Heartbeat <= 0 {
		errs = append(errs, errors.New("CLUSTER_HEARTBEAT must be positive"))
	}
	if c.LeaseTTL < 2*c.Heartbeat {
		errs = append(errs, errors.New("CLUSTER_LEASE_TTL must be at least twice CLUSTER_HEARTBEAT"))
	}
	if c.Replicas < 1 {
		errs = append(errs, errors.New("CLUSTER_REPLICAS must be at least 1"))
	}
	if c.Replicas > 1 && c.AdvertiseURL == "" {
		errs = append(errs, errors.New("CLUSTER_ADVERTISE_URL is required when CLUSTER_REPLICAS is above 1"))
	}
	if c.Resync <= 0 {
		errs = append(errs, errors.New("CLUSTER_RESYNC must be positive"))
	}
	return errors.Join(errs...)
}
