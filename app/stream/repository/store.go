// Package repository stores what the stream engine commits in SQLite.
package repository

import (
	"context"
	"database/sql"
	"fmt"

	alerts "td-alerts/app/alerts/repository"
	rules "td-alerts/app/rules/repository"
	"td-alerts/app/stream/domain"
)

// Store implements the stream service's Store port.
type Store struct {
	db *sql.DB
}

// NewStore returns a store that writes through db, the single-connection writer.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Commit writes step in one transaction. It is not cancelled with ctx: memory is
// already ahead of the disk, and a half-done step must not depend on a client.
func (s *Store) Commit(ctx context.Context, step domain.Step) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, sym := range step.Evict {
		if _, err := tx.ExecContext(ctx, `DELETE FROM symbol_state WHERE symbol = ?`, sym); err != nil {
			return fmt.Errorf("commit step: evict %s: %w", sym, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM bars WHERE symbol = ?`, sym); err != nil {
			return fmt.Errorf("commit step: evict %s: %w", sym, err)
		}
	}
	if err := alerts.Insert(ctx, tx, step.Alerts...); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	if err := rules.SaveState(ctx, tx, step.RuleStates...); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	for _, sym := range step.Symbols {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO symbol_state (symbol, last_tick_ts, last_price) VALUES (?, ?, ?)
			ON CONFLICT (symbol) DO UPDATE SET last_tick_ts = excluded.last_tick_ts, last_price = excluded.last_price`,
			sym.Symbol, sym.LastTick.UnixNano(), sym.LastPrice,
		); err != nil {
			return fmt.Errorf("commit step: symbol %s: %w", sym.Symbol, err)
		}
	}
	for _, c := range step.Bars {
		b := c.Bar
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO bars (symbol, interval, start, open, high, low, close) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			c.Symbol, c.Interval, b.Start.UnixNano(), b.Open, b.High, b.Low, b.Close,
		); err != nil {
			return fmt.Errorf("commit step: bar %s %s: %w", c.Symbol, c.Interval, err)
		}
	}
	for _, sym := range step.Forget {
		if _, err := tx.ExecContext(ctx, `DELETE FROM symbol_state WHERE symbol = ?`, sym); err != nil {
			return fmt.Errorf("commit step: forget %s: %w", sym, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	return nil
}
