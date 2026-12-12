// Package postgres stores what the stream engine commits in Postgres.
package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"slices"

	alerts "td-alerts/app/alerts/domain"
	alertspg "td-alerts/app/alerts/repository/postgres"
	rules "td-alerts/app/rules/domain"
	rulespg "td-alerts/app/rules/repository/postgres"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// Store implements the stream service's Store port.
type Store struct {
	db    *sql.DB
	fence Fence
}

// Fence checks, inside the commit's transaction, which of the shards (see
// service.Shard) this instance does not own any more, and holds the lease rows
// of the others until the commit ends (the cluster repository's Fence).
type Fence func(ctx context.Context, tx *sql.Tx, symbols []string) (notOwned []string, err error)

// Option configures a Store.
type Option func(*Store)

// WithFence makes every commit fenced: the alerts, rule states, last ticks,
// bars, evictions and forgets of shards not owned are left out, the rest is
// committed, and Commit returns service.ErrFenced with those shards. nil (the
// default) commits everything: a single instance owns every symbol.
func WithFence(f Fence) Option { return func(s *Store) { s.fence = f } }

// NewStore returns a store that writes through db, the pool.
func NewStore(db *sql.DB, opts ...Option) *Store {
	s := &Store{db: db}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Commit writes step in one transaction, in the order the Step documents, and
// trims the stored bars of every series that closed a bar. It is not cancelled
// with ctx: memory is already ahead of the disk, and a half-done step must not
// depend on a client. With WithFence, the shards not owned are left out and
// reported as service.ErrFenced after the rest is committed.
func (s *Store) Commit(ctx context.Context, step domain.Step) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var fenced []string
	if shards := shardsOf(step); s.fence != nil && len(shards) > 0 {
		if fenced, err = s.fence(ctx, tx, shards); err != nil {
			return fmt.Errorf("commit step: fence: %w", err)
		}
		step = without(step, fenced)
	}
	if err := write(ctx, tx, step); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit step: %w", err)
	}
	if len(fenced) > 0 {
		return service.ErrFenced{Symbols: fenced}
	}
	return nil
}

// write writes step in tx, in the order the Step documents.
func write(ctx context.Context, tx *sql.Tx, step domain.Step) error {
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
	return nil
}

// shardsOf lists the shards step writes, in first-seen order.
func shardsOf(step domain.Step) []string {
	var out []string
	add := func(symbol string) {
		if k := service.Shard(symbol); !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	for _, n := range step.Evict {
		add(n)
	}
	for _, k := range step.Rewrite {
		add(k.Symbol)
	}
	for _, a := range step.Alerts {
		add(a.Symbol)
	}
	for _, st := range step.RuleStates {
		add(st.Symbol)
	}
	for _, st := range step.Symbols {
		add(st.Symbol)
	}
	for _, c := range step.Bars {
		add(c.Symbol)
	}
	for _, n := range step.Forget {
		add(n)
	}
	return out
}

// without returns step without anything of the shards.
func without(step domain.Step, shards []string) domain.Step {
	if len(shards) == 0 {
		return step
	}
	out := func(symbol string) bool { return slices.Contains(shards, service.Shard(symbol)) }
	keep := func(names []string) []string {
		return slices.DeleteFunc(slices.Clone(names), out)
	}
	return domain.Step{
		Evict:      keep(step.Evict),
		Rewrite:    slices.DeleteFunc(slices.Clone(step.Rewrite), func(k domain.SeriesKey) bool { return out(k.Symbol) }),
		Alerts:     slices.DeleteFunc(slices.Clone(step.Alerts), func(a alerts.Alert) bool { return out(a.Symbol) }),
		RuleStates: slices.DeleteFunc(slices.Clone(step.RuleStates), func(st rules.RuleState) bool { return out(st.Symbol) }),
		Symbols:    slices.DeleteFunc(slices.Clone(step.Symbols), func(st domain.SymbolState) bool { return out(st.Symbol) }),
		Bars:       slices.DeleteFunc(slices.Clone(step.Bars), func(c domain.Candle) bool { return out(c.Symbol) }),
		Forget:     keep(step.Forget),
	}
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
