package cli

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	clusterpg "td-alerts/app/cluster/repository/postgres"
	clustersvc "td-alerts/app/cluster/service"
	"td-alerts/app/server"
)

// clustered reports whether this configuration runs several instances on one Postgres: only then
// is the cluster service built; SQLite or CLUSTER_REPLICAS=1 use clustersvc.Solo.
func (c Config) clustered() bool {
	return c.DatabaseURL.Reveal() != "" && c.Cluster.Replicas > 1
}

// replicas is the number of instances sharing the credit budget: CLUSTER_REPLICAS when clustered,
// else 1.
func (c Config) replicas() int {
	if c.clustered() {
		return c.Cluster.Replicas
	}
	return 1
}

// validateCluster checks the cluster settings; they matter only with Postgres.
func (c Config) validateCluster() error {
	if c.DatabaseURL.Reveal() == "" {
		return nil
	}
	var errs []error
	errs = append(errs, c.Cluster.Validate())
	if c.clustered() {
		if c.InstanceID == "" {
			errs = append(errs, errors.New("INSTANCE_ID is required when CLUSTER_REPLICAS is above 1 (the hostname is empty)"))
		}
		if c.MarketData.Credits.CreditsPerMinute >= 1 && c.MarketData.Credits.CreditsPerMinute/c.Cluster.Replicas < 1 {
			errs = append(errs, errors.New("TWELVEDATA_CREDITS_PER_MINUTE / CLUSTER_REPLICAS must be at least 1"))
		}
	}
	return errors.Join(errs...)
}

// wireCluster runs first: it chooses the ownership every module follows. With SQLite or a single
// replica that is clustersvc.Solo (owns everything, no fence, never forwards); otherwise the Postgres
// cluster service, whose heartbeat serve runs first and stops last-but-first (see runOrdered), and
// whose fence the Postgres stores of stream, daily and news use.
func wireCluster(w *wiring) error {
	w.ownership = clustersvc.Solo{}
	if !w.cfg.clustered() || !w.store.pg {
		return nil
	}
	store := &heartbeatStore{Store: clusterpg.NewStore(w.store.write)}
	w.cluster = clustersvc.New(w.cfg.Cluster, w.cfg.InstanceID, store, clustersvc.WithLogger(w.logger))
	w.ownership = w.cluster
	w.fence = clusterpg.FenceFor(w.cfg.InstanceID)
	if w.readiness != nil {
		ttl := w.cfg.Cluster.LeaseTTL
		w.readiness.Register(server.Check{Name: "cluster", Func: func(context.Context) error {
			return store.registered(ttl)
		}})
	}
	return nil
}

// heartbeatStore remembers when this member last saw itself in the live set, for /readyz.
type heartbeatStore struct {
	clustersvc.Store
	last atomic.Int64 // unix nanoseconds of the last heartbeat that listed this member
}

func (s *heartbeatStore) Heartbeat(ctx context.Context, me, url string, ttl time.Duration) ([]string, error) {
	live, err := s.Store.Heartbeat(ctx, me, url, ttl)
	if err == nil && slices.Contains(live, me) {
		s.last.Store(time.Now().UnixNano())
	}
	return live, err
}

// registered is nil while the last heartbeat that listed this member is younger than ttl.
func (s *heartbeatStore) registered(ttl time.Duration) error {
	last := s.last.Load()
	if last == 0 {
		return errors.New("cluster member not registered yet")
	}
	if time.Since(time.Unix(0, last)) > ttl {
		return errors.New("cluster heartbeat is older than CLUSTER_LEASE_TTL")
	}
	return nil
}
