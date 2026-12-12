package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func openTemp(t *testing.T) (*DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dir", "td-alerts.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, path
}

func TestOpenMigratesEmptyFileOnce(t *testing.T) {
	db, path := openTemp(t)
	version := func(db *DB) (v int64) {
		t.Helper()
		if err := db.Read.QueryRow(`SELECT max(version_id) FROM goose_db_version`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	first := version(db)
	if first < 1 {
		t.Fatalf("version after first open = %d", first)
	}
	if _, err := db.Write.Exec(`INSERT INTO symbol_state VALUES ('EVAL:A', 1, 1.5)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	again, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if v := version(again); v != first {
		t.Errorf("version after reopen = %d, want %d", v, first)
	}
	var n int
	if err := again.Read.QueryRow(`SELECT count(*) FROM symbol_state`).Scan(&n); err != nil || n != 1 {
		t.Errorf("rows after reopen = %d, %v; want 1 kept", n, err)
	}
}

func TestPragmas(t *testing.T) {
	db, _ := openTemp(t)
	checks := []struct {
		pool  *sql.DB
		query string
		want  string
	}{
		{db.Write, `PRAGMA journal_mode`, "wal"},
		{db.Write, `PRAGMA synchronous`, "1"}, // NORMAL
		{db.Write, `PRAGMA foreign_keys`, "1"},
		{db.Write, `PRAGMA busy_timeout`, "5000"},
		{db.Read, `PRAGMA busy_timeout`, "5000"},
	}
	for _, c := range checks {
		var got string
		if err := c.pool.QueryRow(c.query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s = %s, want %s", c.query, got, c.want)
		}
	}
	if s := db.Write.Stats(); s.MaxOpenConnections != 1 {
		t.Errorf("writer pool = %d connections, want 1", s.MaxOpenConnections)
	}
}

func TestReadPoolCannotWrite(t *testing.T) {
	db, _ := openTemp(t)
	_, err := db.Read.Exec(`INSERT INTO symbol_state VALUES ('EVAL:A', 1, 1.5)`)
	if err == nil {
		t.Fatal("write through the read pool succeeded")
	}
}

// TestTablesRoundTrip writes one row to every table through the writer and reads
// it back through the reader.
func TestTablesRoundTrip(t *testing.T) {
	db, _ := openTemp(t)
	tables := []struct {
		table  string
		insert string
		args   []any
	}{
		{"rules", `INSERT INTO rules VALUES (?, ?, ?, ?, ?, ?, ?)`,
			[]any{"r1", "u1", "EUR/USD up", `["EUR/USD"]`, `{"left":{"price":{}},"op":"gt","right":{"value":1}}`, "stream", int64(1797087600000000000)}},
		{"rule_state", `INSERT INTO rule_state VALUES (?, ?, ?, ?)`,
			[]any{"r1", "EUR/USD", int64(1), `{"price":{"state":"present","number":1.5}}`}},
		{"alerts", `INSERT INTO alerts VALUES (?, ?, ?, ?, ?, ?, ?)`,
			[]any{"a1", "u1", "r1", "EUR/USD", int64(1797087600480000000), int64(1797087850012345000), `{"price":1.0852}`}},
		{"symbol_state", `INSERT INTO symbol_state VALUES (?, ?, ?)`,
			[]any{"EUR/USD", int64(1797087600480000000), 1.0852}},
		{"bars", `INSERT INTO bars VALUES (?, ?, ?, ?, ?, ?, ?)`,
			[]any{"EUR/USD", "1min", int64(1797087600000000000), 1.08, 1.09, 1.07, 1.085}},
		{"daily_cursors", `INSERT INTO daily_cursors VALUES (?, ?, ?)`,
			[]any{"r1", "EUR/USD", "2026-12-11"}},
		{"news", `INSERT INTO news VALUES (?, ?, ?, ?)`,
			[]any{"r1", "EUR/USD", "n1", int64(1)}},
	}
	for _, tt := range tables {
		if _, err := db.Write.Exec(tt.insert, tt.args...); err != nil {
			t.Fatalf("%s: insert: %v", tt.table, err)
		}
		got := make([]any, len(tt.args))
		ptrs := make([]any, len(got))
		for i := range got {
			ptrs[i] = &got[i]
		}
		if err := db.Read.QueryRow(`SELECT * FROM ` + tt.table).Scan(ptrs...); err != nil {
			t.Fatalf("%s: select: %v", tt.table, err)
		}
		for i := range got {
			if b, ok := got[i].([]byte); ok {
				got[i] = string(b)
			}
			if got[i] != tt.args[i] {
				t.Errorf("%s column %d = %#v, want %#v", tt.table, i, got[i], tt.args[i])
			}
		}
	}
}

func TestDeletingRuleDeletesItsState(t *testing.T) {
	db, _ := openTemp(t)
	for _, q := range []string{
		`INSERT INTO rules VALUES ('r1', 'u1', 'n', '[]', '{}', 'daily', 0)`,
		`INSERT INTO rule_state VALUES ('r1', 'AAPL', 0, NULL)`,
		`INSERT INTO daily_cursors VALUES ('r1', 'AAPL', '2026-12-11')`,
		`INSERT INTO news VALUES ('r1', 'AAPL', '', 1)`,
		`INSERT INTO alerts VALUES ('a1', 'u1', 'r1', 'AAPL', 0, 0, '{}')`,
		`DELETE FROM rules WHERE id = 'r1'`,
	} {
		if _, err := db.Write.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for table, want := range map[string]int{"rule_state": 0, "daily_cursors": 0, "news": 0, "alerts": 1} {
		var n int
		if err := db.Read.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s has %d rows, want %d", table, n, want)
		}
	}
	if _, err := db.Write.Exec(`INSERT INTO rule_state VALUES ('gone', 'AAPL', 0, NULL)`); err == nil {
		t.Error("state of a missing rule was accepted")
	}
}

func TestNewsEmptyIdOnlyAsBaselineMarker(t *testing.T) {
	db, _ := openTemp(t)
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES ('r1', 'u1', 'n', '[]', '{}', 'daily', 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write.Exec(`INSERT INTO news VALUES ('r1', 'AAPL', '', 1)`); err != nil {
		t.Errorf("baseline marker rejected: %v", err)
	}
	if _, err := db.Write.Exec(`INSERT INTO news VALUES ('r1', 'MSFT', '', 0)`); err == nil {
		t.Error("empty id without baseline accepted")
	}
}

func TestOpenFailsOnUnwritablePath(t *testing.T) {
	if _, err := Open(context.Background(), "/dev/null/td-alerts.db"); err == nil {
		t.Fatal("want an error")
	}
}

func TestLatestDetectedAtUsesIndex(t *testing.T) {
	db, _ := openTemp(t)
	rows, err := db.Read.Query(`EXPLAIN QUERY PLAN SELECT COALESCE(MAX(detected_at), 0) FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan += detail + "\n"
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "alerts_by_detected_at") || strings.Contains(plan, "SCAN alerts") {
		t.Errorf("plan = %q, want a search on index alerts_by_detected_at", plan)
	}
}
