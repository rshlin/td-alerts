// Package pgtest runs the Postgres tests of a package on one throwaway container:
// Main starts it for the whole test binary, and every test gets a fresh schema.
// It needs Docker; without it the tests fail with a clear message, never skip.
// Test support only: import it from _test.go files.
package pgtest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers "pgx"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	pgplatform "td-alerts/app/platform/postgres"
)

// image is the server the tests run on.
const image = "postgres:17-alpine"

// maxConns is the pool size of a test database: enough for concurrent committers.
const maxConns = 8

var (
	// base is the container's DSN; empty until Main has started it.
	base string
	// admin creates the schemas.
	admin *sql.DB
	// schemas numbers the schemas of this test binary.
	schemas atomic.Int64
)

// Main starts the container, runs the tests and removes the container. Call it
// from TestMain.
func Main(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	// The image is public: an empty auth config keeps testcontainers away from the
	// credential helpers of ~/.docker/config.json, which can prompt or stall.
	if _, ok := os.LookupEnv("DOCKER_AUTH_CONFIG"); !ok {
		_ = os.Setenv("DOCKER_AUTH_CONFIG", "{}")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	ctr, err := tcpostgres.Run(ctx, image,
		tcpostgres.WithDatabase("tdalerts"),
		tcpostgres.WithUsername("tdalerts"),
		tcpostgres.WithPassword("tdalerts"),
		tcpostgres.BasicWaitStrategies(),
	)
	cancel()
	if ctr != nil {
		defer func() { _ = testcontainers.TerminateContainer(ctr) }()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: the Postgres tests need Docker to start %s: %v\n", image, err)
		return 1
	}
	dsn, err := ctr.ConnectionString(context.Background(), "sslmode=disable")
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: %v\n", err)
		return 1
	}
	admin, err = sql.Open("pgx", dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: %v\n", err)
		return 1
	}
	defer func() { _ = admin.Close() }()
	base = dsn
	return m.Run()
}

// URL creates a fresh empty schema and returns a DSN whose search_path is that
// schema, so everything the test creates lands in it.
func URL(t *testing.T) string {
	t.Helper()
	if base == "" {
		t.Fatal("pgtest: the container is not running; call pgtest.Main(m) from TestMain")
	}
	schema := fmt.Sprintf("t_%d", schemas.Add(1))
	if _, err := admin.ExecContext(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("pgtest: create schema %s: %v", schema, err)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

// Open opens a fresh migrated database for the test, the same pool as write and
// read. reopen closes it and opens the same schema again, as a restart does.
// Everything is closed when the test ends.
func Open(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB)) {
	t.Helper()
	dsn := URL(t)
	var db *pgplatform.DB
	open := func() (*sql.DB, *sql.DB) {
		t.Helper()
		var err error
		db, err = pgplatform.Open(t.Context(), dsn, maxConns)
		if err != nil {
			t.Fatalf("pgtest: %v", err)
		}
		return db.Write, db.Read
	}
	t.Cleanup(func() {
		if db != nil {
			_ = db.Close()
		}
	})
	write, read = open()
	return write, read, func() (*sql.DB, *sql.DB) {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatalf("pgtest: close: %v", err)
		}
		db = nil
		return open()
	}
}
