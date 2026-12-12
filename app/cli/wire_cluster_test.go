package cli

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clustersvc "td-alerts/app/cluster/service"
	"td-alerts/app/platform/metrics"
	pgplatform "td-alerts/app/platform/postgres"
	"td-alerts/app/platform/postgres/pgtest"
	"td-alerts/app/server"
)

func TestClusterConfig(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	if cfg.InstanceID != host || cfg.Cluster.Heartbeat != 2*time.Second || cfg.Cluster.LeaseTTL != 10*time.Second ||
		cfg.Cluster.Replicas != 1 || cfg.Cluster.AdvertiseURL != "" {
		t.Errorf("defaults: id %q, %+v", cfg.InstanceID, cfg.Cluster)
	}
	if cfg.replicas() != 1 || cfg.clustered() {
		t.Errorf("SQLite: replicas %d clustered %v", cfg.replicas(), cfg.clustered())
	}

	const pg = "postgres://u:p@h/db"
	tests := []struct {
		name    string
		environ map[string]string
		want    []string // substrings of the error; none means valid
	}{
		{"sqlite ignores replicas", map[string]string{"CLUSTER_REPLICAS": "3"}, nil},
		{"postgres one replica", map[string]string{"DATABASE_URL": pg}, nil},
		{"postgres replicas need advertise", map[string]string{"DATABASE_URL": pg, "CLUSTER_REPLICAS": "2"},
			[]string{"CLUSTER_ADVERTISE_URL"}},
		{"postgres replicas with advertise", map[string]string{"DATABASE_URL": pg, "CLUSTER_REPLICAS": "2",
			"CLUSTER_ADVERTISE_URL": "http://a:10000", "INSTANCE_ID": "a"}, nil},
		{"postgres bad timings", map[string]string{"DATABASE_URL": pg, "CLUSTER_HEARTBEAT": "1s", "CLUSTER_LEASE_TTL": "1s", "CLUSTER_RESYNC": "0s",
			"CLUSTER_REPLICAS": "0"}, []string{"CLUSTER_RESYNC", "CLUSTER_LEASE_TTL", "CLUSTER_REPLICAS"}},
		{"credits below replicas", map[string]string{"DATABASE_URL": pg, "CLUSTER_REPLICAS": "3",
			"CLUSTER_ADVERTISE_URL": "http://a:10000", "TWELVEDATA_CREDITS_PER_MINUTE": "2"}, []string{"CLUSTER_REPLICAS"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(withKey(tt.environ))
			if len(tt.want) == 0 {
				if err != nil {
					t.Fatalf("loadConfig = %v, want valid", err)
				}
				return
			}
			if err == nil {
				t.Fatal("loadConfig = nil error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %s", err, want)
				}
			}
		})
	}

	cfg, err = loadConfig(withKey(map[string]string{"DATABASE_URL": pg, "CLUSTER_REPLICAS": "2",
		"CLUSTER_ADVERTISE_URL": "http://a:10000", "INSTANCE_ID": "pod-0", "CLUSTER_HEARTBEAT": "1s", "CLUSTER_LEASE_TTL": "5s"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.InstanceID != "pod-0" || cfg.Cluster.Heartbeat != time.Second || cfg.Cluster.LeaseTTL != 5*time.Second || cfg.replicas() != 2 {
		t.Errorf("overrides: id %q, %+v", cfg.InstanceID, cfg.Cluster)
	}
}

func TestCreditsAreSplitAcrossReplicas(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{"DATABASE_URL": "postgres://u:p@h/db", "CLUSTER_REPLICAS": "2",
		"CLUSTER_ADVERTISE_URL": "http://a:10000", "TWELVEDATA_CREDITS_PER_MINUTE": "610"}))
	if err != nil {
		t.Fatal(err)
	}
	w := &wiring{cfg: cfg, metrics: metrics.New()}
	if err := wireMarketData(w); err != nil {
		t.Fatal(err)
	}
	if got := w.marketData.Limiter().Remaining(); got != 305 {
		t.Errorf("credits per minute = %d, want 610/2 = 305", got)
	}
}

func TestSoloWithSQLiteOrOneReplica(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{"DB_PATH": filepath.Join(t.TempDir(), "db"), "CLUSTER_REPLICAS": "2"}))
	if err != nil {
		t.Fatal(err)
	}
	s, err := openStorage(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	w := &wiring{cfg: cfg, store: s, readiness: &server.Readiness{}, logger: slog.New(slog.DiscardHandler)}
	if err := wireCluster(w); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.ownership.(clustersvc.Solo); !ok || w.cluster != nil || w.fence != nil {
		t.Errorf("SQLite: ownership %T, cluster %v, fence set %v; want Solo, none", w.ownership, w.cluster, w.fence != nil)
	}

	cfg, err = loadConfig(withKey(map[string]string{"DATABASE_URL": pgtest.URL(t), "CLUSTER_REPLICAS": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	w = &wiring{cfg: cfg, store: storage{pg: true}, logger: slog.New(slog.DiscardHandler)}
	if err := wireCluster(w); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.ownership.(clustersvc.Solo); !ok || w.cluster != nil {
		t.Errorf("Postgres, one replica: ownership %T, want Solo", w.ownership)
	}
}

// freeAddr returns a loopback address nothing listens on now.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestTwoInstancesOnOnePostgresBecomeReady(t *testing.T) {
	dsn := pgtest.URL(t)
	feed, _ := liveStub(t, 0)
	addrs := []string{freeAddr(t), freeAddr(t)}
	type instance struct {
		cancel context.CancelFunc
		done   chan error
	}
	var instances []instance
	for i, id := range []string{"pod-a", "pod-b"} {
		cfg, err := loadConfig(withKey(map[string]string{"DATABASE_URL": dsn, "DATABASE_MAX_CONNS": "4",
			"INSTANCE_ID": id, "CLUSTER_REPLICAS": "2", "CLUSTER_ADVERTISE_URL": "http://" + addrs[i],
			"CLUSTER_HEARTBEAT": "100ms", "CLUSTER_LEASE_TTL": "1s",
			"HTTP_ADDR": addrs[i], "TWELVEDATA_WS_URL": feed, "TWELVEDATA_REST_URL": "http://127.0.0.1:9",
			"DB_PATH": filepath.Join(t.TempDir(), "db")}))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		in := instance{cancel: cancel, done: make(chan error, 1)}
		go func() { in.done <- serve(ctx, cfg, slog.New(slog.DiscardHandler)) }()
		instances = append(instances, in)
		t.Cleanup(cancel)
		// The second starts once the first has migrated the schema.
		waitReady(t, addrs[i])
	}
	for _, addr := range addrs {
		waitReady(t, addr)
	}

	db, err := pgplatform.Open(t.Context(), dsn, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if n := count(t, db.Write, `SELECT count(*) FROM members WHERE id IN ('pod-a', 'pod-b')`); n != 2 {
		t.Errorf("members = %d, want 2", n)
	}
	// Ready means registered; the EVAL lease may still be moving between the two (a join hands it
	// over: released, then taken), so it settles within a few heartbeats.
	eventually(t, "one EVAL lease", 5*time.Second, func() bool {
		return count(t, db.Write, `SELECT count(*) FROM symbol_leases WHERE symbol = 'EVAL' AND expires_at > (extract(epoch from clock_timestamp())*1e9)::bigint`) == 1
	})

	for _, in := range instances {
		in.cancel()
		select {
		case err := <-in.done:
			if err != nil {
				t.Errorf("serve() = %v, want nil", err)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("serve() did not return after cancel")
		}
	}
	// Leave deleted both member rows and the leases.
	if n := count(t, db.Write, `SELECT count(*) FROM members`) + count(t, db.Write, `SELECT count(*) FROM symbol_leases`); n != 0 {
		t.Errorf("members and leases after shutdown = %d, want 0", n)
	}
}

// waitReady polls addr's /readyz until it answers 200.
func waitReady(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/readyz")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			err = &readyError{resp.StatusCode, string(body)}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s not ready: %v", addr, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type readyError struct {
	status int
	body   string
}

func (e *readyError) Error() string { return http.StatusText(e.status) + ": " + e.body }

func TestRunOrderedStopsFirstBeforeTheRest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	restStopped := make(chan struct{})
	var restRunningWhenFirstStopped bool
	go cancel()
	err := runOrdered(ctx, slog.New(slog.DiscardHandler),
		worker{name: "first", run: func(ctx context.Context) error {
			<-ctx.Done()
			select {
			case <-restStopped:
			default:
				restRunningWhenFirstStopped = true
			}
			return nil
		}},
		[]worker{{name: "rest", run: func(ctx context.Context) error {
			<-ctx.Done()
			close(restStopped)
			return nil
		}}})
	if err != nil || !restRunningWhenFirstStopped {
		t.Errorf("err %v, rest running when first stopped %v; want nil, true", err, restRunningWhenFirstStopped)
	}
}
