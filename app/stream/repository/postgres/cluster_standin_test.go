package postgres_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"
)

// Stand-in for task S1's lease table and repository Fence (deleted at the merge).

func createLeases(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`CREATE TABLE symbol_leases (symbol TEXT PRIMARY KEY, owner TEXT NOT NULL, expires_at BIGINT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
}

// setLease makes owner the lease holder of the shards, as an acquire after the
// old lease expired or was released does.
func setLease(t *testing.T, db *sql.DB, owner string, shards ...string) {
	t.Helper()
	for _, s := range shards {
		if _, err := db.Exec(`INSERT INTO symbol_leases VALUES ($1, $2, 9223372036854775807)
			ON CONFLICT (symbol) DO UPDATE SET owner = excluded.owner`, s, owner); err != nil {
			t.Fatal(err)
		}
	}
}

// releaseLeases deletes owner's leases of the shards.
func releaseLeases(t *testing.T, db *sql.DB, owner string, shards ...string) {
	t.Helper()
	for _, s := range shards {
		if _, err := db.Exec(`DELETE FROM symbol_leases WHERE symbol = $1 AND owner = $2`, s, owner); err != nil {
			t.Fatal(err)
		}
	}
}

func fenceFor(me string) func(ctx context.Context, tx *sql.Tx, symbols []string) ([]string, error) {
	return func(ctx context.Context, tx *sql.Tx, symbols []string) ([]string, error) {
		rows, err := tx.QueryContext(ctx, `SELECT symbol FROM symbol_leases
			WHERE symbol = ANY($1) AND owner = $2 AND expires_at > 0 FOR SHARE`, symbols, me)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		var owned []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			owned = append(owned, s)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return slices.DeleteFunc(slices.Clone(symbols), func(s string) bool { return slices.Contains(owned, s) }), nil
	}
}
