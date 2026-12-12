// Package postgres stores what the stream engine commits in Postgres.
package postgres

import (
	"context"
	"database/sql"
	"fmt"

	alertspg "td-alerts/app/alerts/repository/postgres"
	rulespg "td-alerts/app/rules/repository/postgres"
	"td-alerts/app/stream/domain"
)

// Store implements the stream service's Store port.
type Store struct {
	db *sql.DB
}

// NewStore returns a store that writes through db, the pool.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// Commit writes step in one transaction, in the order the Step documents, and
// trims the stored bars of every series that closed a bar. It is not cancelled
// with ctx: memory is already ahead of the disk, and a half-done step must not
// depend on a client.
func (s *Store) Commit(ctx context.Context, step domain.Step) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, sym := range step.Evict {
		if _, err := tx.ExecContext(ctx, `DELETE FROM symbol_state WHERE symbol = $1`, sym); err != nil {
			return fmt.Errorf("commit step: evict %s: %w", sym, err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM bars WHERE symbol = $1`, sym); err != nil {
			return fmt.Errorf("commit step: evict %s: %w", sym, err)
		}
	}
	for _, k := range step.Rewrite {
		if _, err := tx.ExecContext(ctx, `DELETE FROM bars WHERE symbol = $1 AND "interval" = $2`, k.Symbol, k.Interval); err != nil {
			return fmt.Errorf("commit step: rewrite %s %s: %w", k.Symbol, k.Interval, err)
		}
	}
	if err := alertspg.Insert(ctx, tx, step.Alerts...); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	if err := rulespg.SaveState(ctx, tx, step.RuleStates...); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	for _, sym := range step.Symbols {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO symbol_state (symbol, last_tick_ts, last_price) VALUES ($1, $2, $3)
			ON CONFLICT (symbol) DO UPDATE SET last_tick_ts = excluded.last_tick_ts, last_price = excluded.last_price`,
			sym.Symbol, sym.LastTick.UnixNano(), sym.LastPrice,
		); err != nil {
			return fmt.Errorf("commit step: symbol %s: %w", sym.Symbol, err)
		}
	}
	for _, c := range step.Bars {
		b := c.Bar
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO bars (symbol, "interval", start, open, high, low, close) VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (symbol, "interval", start) DO UPDATE SET
				open = excluded.open, high = excluded.high, low = excluded.low, close = excluded.close`,
			c.Symbol, c.Interval, b.Start.UnixNano(), b.Open, b.High, b.Low, b.Close,
		); err != nil {
			return fmt.Errorf("commit step: bar %s %s: %w", c.Symbol, c.Interval, err)
		}
	}
	if err := trim(ctx, tx, step.Bars); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	for _, sym := range step.Forget {
		if _, err := tx.ExecContext(ctx, `DELETE FROM symbol_state WHERE symbol = $1`, sym); err != nil {
			return fmt.Errorf("commit step: forget %s: %w", sym, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	return nil
}

// trim bounds the stored closed bars of every series that closed a bar in the
// step (it appears twice or more) to domain.MaxRetention, plus the open candle.
// Memory keeps fewer for most rules; a restart replays at most MaxRetention.
func trim(ctx context.Context, tx *sql.Tx, bars []domain.Candle) error {
	type series struct{ symbol, interval string }
	seen := map[series]int{}
	for _, c := range bars {
		k := series{c.Symbol, c.Interval}
		seen[k]++
		if seen[k] != 2 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM bars WHERE symbol = $1 AND "interval" = $2 AND start < (
				SELECT start FROM bars WHERE symbol = $1 AND "interval" = $2
				ORDER BY start DESC LIMIT 1 OFFSET $3)`,
			k.symbol, k.interval, domain.MaxRetention,
		); err != nil {
			return fmt.Errorf("trim bars %s %s: %w", k.symbol, k.interval, err)
		}
	}
	return nil
}
