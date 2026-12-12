// Package postgres keeps the cluster's members and symbol leases in Postgres, and fences
// the commits of the other modules against them.
//
// Every time is the database clock (clock_timestamp() in unix nanoseconds), never an
// instance's, so instances with skewed clocks agree on who is live and which lease expired.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"td-alerts/app/cluster/domain"
	"td-alerts/app/cluster/service"
)

// nowNanos is the database's current time in unix nanoseconds.
const nowNanos = `(extract(epoch from clock_timestamp()) * 1e9)::bigint`

// Store implements the cluster service's Store.
type Store struct{ db *sql.DB }

var _ service.Store = (*Store)(nil)

// NewStore returns a Store over the pool.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Heartbeat upserts member me and returns the members heard from within ttl.
func (s *Store) Heartbeat(ctx context.Context, me, url string, ttl time.Duration) ([]string, error) {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO members (id, advertise_url, heartbeat_at)
		VALUES ($1, $2, `+nowNanos+`)
		ON CONFLICT (id) DO UPDATE SET advertise_url = EXCLUDED.advertise_url, heartbeat_at = EXCLUDED.heartbeat_at`,
		me, url); err != nil {
		return nil, fmt.Errorf("upsert member: %w", err)
	}
	return s.strings(ctx, `SELECT id FROM members WHERE heartbeat_at > `+nowNanos+` - $1 ORDER BY id`, ttl.Nanoseconds())
}

// Renew extends me's unexpired leases of keys to now+ttl.
func (s *Store) Renew(ctx context.Context, me string, ttl time.Duration, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	return s.strings(ctx, `UPDATE symbol_leases SET expires_at = `+nowNanos+` + $3
		WHERE owner = $1 AND symbol = ANY($2) AND expires_at > `+nowNanos+`
		RETURNING symbol`, me, keys, ttl.Nanoseconds())
}

// Acquire takes the leases of keys that are free, expired or me's.
func (s *Store) Acquire(ctx context.Context, me string, ttl time.Duration, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	return s.strings(ctx, `INSERT INTO symbol_leases (symbol, owner, expires_at)
		SELECT k, $1, `+nowNanos+` + $3 FROM unnest($2::text[]) AS k
		ON CONFLICT (symbol) DO UPDATE SET owner = EXCLUDED.owner, expires_at = EXCLUDED.expires_at
		WHERE symbol_leases.expires_at < `+nowNanos+` OR symbol_leases.owner = EXCLUDED.owner
		RETURNING symbol`, me, keys, ttl.Nanoseconds())
}

// Release deletes me's leases of keys.
func (s *Store) Release(ctx context.Context, me string, keys []string) error {
	if len(keys) == 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM symbol_leases WHERE owner = $1 AND symbol = ANY($2)`, me, keys); err != nil {
		return fmt.Errorf("release leases: %w", err)
	}
	return nil
}

// Leave deletes member me.
func (s *Store) Leave(ctx context.Context, me string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM members WHERE id = $1`, me); err != nil {
		return fmt.Errorf("delete member: %w", err)
	}
	return nil
}

// Holder returns the holder of key's unexpired lease and its advertise URL.
func (s *Store) Holder(ctx context.Context, key string) (owner, url string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT l.owner, COALESCE(m.advertise_url, '')
		FROM symbol_leases l LEFT JOIN members m ON m.id = l.owner
		WHERE l.symbol = $1 AND l.expires_at > `+nowNanos, key).Scan(&owner, &url)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", domain.ErrNoOwner
	}
	if err != nil {
		return "", "", fmt.Errorf("lease holder: %w", err)
	}
	return owner, url, nil
}

// RuleSymbols returns the distinct symbols of every stored rule, sorted.
func (s *Store) RuleSymbols(ctx context.Context) ([]string, error) {
	lists, err := s.strings(ctx, `SELECT symbols FROM rules`)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, l := range lists {
		var symbols []string
		if err := json.Unmarshal([]byte(l), &symbols); err != nil {
			return nil, fmt.Errorf("decode rule symbols: %w", err)
		}
		for _, sym := range symbols {
			if !seen[sym] {
				seen[sym] = true
				out = append(out, sym)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func (s *Store) strings(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return scanStrings(rows)
}

func scanStrings(rows *sql.Rows) ([]string, error) {
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// FenceFunc is the fence the stream, daily and news Postgres stores take (WithFence).
type FenceFunc = service.Fence[*sql.Tx]

// Fence returns the symbols, in the order given and without repeats, whose lease key me
// does not hold unexpired at this moment of tx. The held lease rows stay locked FOR SHARE
// until tx ends, so no other instance takes them while the commit runs.
func Fence(ctx context.Context, tx *sql.Tx, me string, symbols []string) ([]string, error) {
	if len(symbols) == 0 {
		return nil, nil
	}
	var keys []string
	for _, sym := range symbols {
		if k := domain.Shard(sym); !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys) // one lock order for every committer
	rows, err := tx.QueryContext(ctx, `SELECT symbol FROM symbol_leases
		WHERE symbol = ANY($1) AND owner = $2 AND expires_at > `+nowNanos+`
		ORDER BY symbol FOR SHARE`, keys, me)
	if err != nil {
		return nil, fmt.Errorf("fence: %w", err)
	}
	held, err := scanStrings(rows)
	if err != nil {
		return nil, fmt.Errorf("fence: %w", err)
	}
	var notOwned []string
	for _, sym := range symbols {
		if !slices.Contains(held, domain.Shard(sym)) && !slices.Contains(notOwned, sym) {
			notOwned = append(notOwned, sym)
		}
	}
	return notOwned, nil
}

// FenceFor returns Fence for instance me, the value a store's WithFence takes.
func FenceFor(me string) FenceFunc {
	return func(ctx context.Context, tx *sql.Tx, symbols []string) ([]string, error) {
		return Fence(ctx, tx, me, symbols)
	}
}
