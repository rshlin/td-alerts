// Package rulestore keeps rules in one SQLite file.
package rulestore

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/ncruces/go-sqlite3/driver" // registers "sqlite3"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

// Enums are stored as their domain values. owner_idx is missing on purpose: the
// journal assigns it anew in every process.
const schema = `
CREATE TABLE IF NOT EXISTS rules (
	id TEXT NOT NULL UNIQUE,
	owner TEXT NOT NULL,
	version INTEGER NOT NULL,
	symbol TEXT NOT NULL,
	series_kind INTEGER NOT NULL,
	series_base INTEGER NOT NULL,
	series_n INTEGER NOT NULL,
	series_window_ns INTEGER NOT NULL,
	mode INTEGER NOT NULL,
	level REAL NOT NULL,
	rearm INTEGER NOT NULL,
	cooldown_ns INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS rules_by_owner ON rules (owner);`

const columns = `id, owner, version, symbol, series_kind, series_base, series_n,
	series_window_ns, mode, level, rearm, cooldown_ns`

// Store implements ports.RuleStore.
type Store struct{ db *sql.DB }

var _ ports.RuleStore = (*Store)(nil)

// Open opens the database at path and creates it, with its directory, if needed.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("rule store: %w", err)
	}
	// With WAL, synchronous=normal can lose the latest commits in a power failure
	// but never corrupts the file.
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?_pragma=journal_mode(wal)&_pragma=synchronous(normal)"
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("rule store: %w", err)
	}
	// SQLite has one writer. Further connections would poll its lock and fail after a
	// minute, while waiting for the only connection is in order and without a limit.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("rule store %s: %w", path, err)
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Put implements ports.RuleStore. It stores all rules or none. Rules are
// immutable, so an ID that is already stored is an error.
func (s *Store) Put(ctx context.Context, rules []*domain.Rule) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("rule store: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	insert, err := tx.PrepareContext(ctx, `INSERT INTO rules (`+columns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("rule store: %w", err)
	}
	defer func() { _ = insert.Close() }()
	for _, r := range rules {
		if _, err := insert.ExecContext(ctx, r.ID, r.Owner, r.Version, r.Symbol, r.Series.Kind, r.Series.Base, r.Series.N,
			r.Series.Window, r.Mode, r.Level, r.Rearm, r.Cooldown); err != nil {
			return fmt.Errorf("rule store: put %s: %w", r.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("rule store: %w", err)
	}
	return nil
}

// Delete implements ports.RuleStore.
func (s *Store) Delete(ctx context.Context, owner, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM rules WHERE id = ? AND owner = ?`, id, owner)
	if err != nil {
		return fmt.Errorf("rule store: delete %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("rule store: delete %s: %w", id, err)
	}
	if n == 0 {
		return ports.ErrRuleNotFound
	}
	return nil
}

// List implements ports.RuleStore. It returns the rules in the order they were
// stored; owner "" means all owners.
func (s *Store) List(ctx context.Context, owner string) ([]*domain.Rule, error) {
	query, args := `SELECT `+columns+` FROM rules ORDER BY rowid`, []any(nil)
	if owner != "" {
		query, args = `SELECT `+columns+` FROM rules WHERE owner = ? ORDER BY rowid`, []any{owner}
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("rule store: list: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rules []*domain.Rule
	for rows.Next() {
		r := &domain.Rule{}
		if err := rows.Scan(&r.ID, &r.Owner, &r.Version, &r.Symbol, &r.Series.Kind, &r.Series.Base, &r.Series.N,
			&r.Series.Window, &r.Mode, &r.Level, &r.Rearm, &r.Cooldown); err != nil {
			return nil, fmt.Errorf("rule store: list: %w", err)
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rule store: list: %w", err)
	}
	return rules, nil
}
