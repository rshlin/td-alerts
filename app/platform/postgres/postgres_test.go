package postgres_test

import (
	"context"
	"strings"
	"testing"

	pgplatform "td-alerts/app/platform/postgres"
	"td-alerts/app/platform/postgres/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestOpenAppliesMigrations(t *testing.T) {
	db, err := pgplatform.Open(context.Background(), pgtest.URL(t), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	for _, table := range []string{"rules", "rule_state", "alerts", "symbol_state", "bars", "daily_cursors", "news"} {
		var n int
		err := db.Read.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname = current_schema() AND tablename = $1`, table).Scan(&n)
		if err != nil || n != 1 {
			t.Errorf("table %s: count %d, %v; want 1", table, n, err)
		}
	}
	var n int
	err = db.Read.QueryRow(`SELECT count(*) FROM pg_indexes WHERE schemaname = current_schema() AND indexname = 'alerts_by_detected_at'`).Scan(&n)
	if err != nil || n != 1 {
		t.Errorf("index alerts_by_detected_at: count %d, %v; want 1", n, err)
	}
}

func TestOpenBadURLHidesPassword(t *testing.T) {
	for _, url := range []string{
		"postgres://u:s3cret@127.0.0.1:1/x",               // unreachable
		"postgres://u:s3cret@127.0.0.1:1/x?sslmode=bogus", // unparsable
	} {
		db, err := pgplatform.Open(context.Background(), url, 2)
		if err == nil {
			_ = db.Close()
			t.Fatalf("Open(%q) succeeded", url)
		}
		if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("Open(%q) error shows the password: %v", url, err)
		}
	}
}

func TestPgtestReopenKeepsSchema(t *testing.T) {
	write, _, reopen := pgtest.Open(t)
	if _, err := write.Exec(`INSERT INTO symbol_state VALUES ('EVAL:A', 1, 1.5)`); err != nil {
		t.Fatal(err)
	}
	_, read := reopen()
	var n int
	if err := read.QueryRow(`SELECT count(*) FROM symbol_state`).Scan(&n); err != nil || n != 1 {
		t.Errorf("rows after reopen = %d, %v; want 1 kept", n, err)
	}

	// Another test's schema starts empty.
	other, _, _ := pgtest.Open(t)
	if err := other.QueryRow(`SELECT count(*) FROM symbol_state`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows in a fresh schema = %d, %v; want 0", n, err)
	}
}
