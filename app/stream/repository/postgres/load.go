package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	cluster "td-alerts/app/cluster/domain"
	"td-alerts/app/condition"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// Load reads what the engine restores from at start: the stream rules, their
// states, the last ticks and the bars, oldest first per series. Call it before
// anything else writes.
func (s *Store) Load(ctx context.Context) (service.Snapshot, error) {
	var snap service.Snapshot
	var err error
	if snap.Rules, err = s.loadRules(ctx); err != nil {
		return service.Snapshot{}, err
	}
	return s.loadShard(ctx, snap, "TRUE")
}

// LoadSymbol reads the stored state of one shard, for an instance that gained
// it (service.Engine.RestoreSymbol): its rule states, last ticks and bars,
// oldest first per series. cluster.EvalShard reads every EVAL: symbol. Rules
// are not read: the engine has them all.
func (s *Store) LoadSymbol(ctx context.Context, symbol string) (service.Snapshot, error) {
	if cluster.Shard(symbol) == cluster.EvalShard {
		return s.loadShard(ctx, service.Snapshot{}, "substr(symbol, 1, 5) = 'EVAL:'")
	}
	return s.loadShard(ctx, service.Snapshot{}, "symbol = $1", symbol)
}

// loadShard reads the rule states, last ticks and bars of the symbols where
// matches, an SQL condition on the column symbol with its args, into snap.
func (s *Store) loadShard(ctx context.Context, snap service.Snapshot, where string, args ...any) (service.Snapshot, error) {
	var err error
	if snap.States, err = s.loadStates(ctx, where, args); err != nil {
		return service.Snapshot{}, err
	}
	if snap.Symbols, err = s.loadSymbols(ctx, where, args); err != nil {
		return service.Snapshot{}, err
	}
	if snap.Bars, err = s.loadBars(ctx, where, args); err != nil {
		return service.Snapshot{}, err
	}
	return snap, nil
}

// each runs query and calls scan for every row.
func (s *Store) each(ctx context.Context, what, query string, args []any, scan func(*sql.Rows) error) error {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("load %s: %w", what, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("load %s: %w", what, err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load %s: %w", what, err)
	}
	return nil
}

func (s *Store) loadRules(ctx context.Context) ([]rules.Rule, error) {
	var out []rules.Rule
	err := s.each(ctx, "rules", `
		SELECT id, user_id, name, symbols, condition, class, created_at FROM rules
		WHERE class = 'stream' ORDER BY created_at, seq`, nil,
		func(rows *sql.Rows) error {
			var r rules.Rule
			var symbols, cond, class string
			var created int64
			if err := rows.Scan(&r.ID, &r.UserID, &r.Name, &symbols, &cond, &class, &created); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(symbols), &r.Symbols); err != nil {
				return fmt.Errorf("symbols of rule %s: %w", r.ID, err)
			}
			r.Condition = json.RawMessage(cond)
			r.Class = rules.Class(class)
			r.CreatedAt = time.Unix(0, created).UTC()
			out = append(out, r)
			return nil
		})
	return out, err
}

func (s *Store) loadStates(ctx context.Context, where string, args []any) ([]rules.RuleState, error) {
	var out []rules.RuleState
	err := s.each(ctx, "rule states", `
		SELECT rule_id, symbol, active, held FROM rule_state
		WHERE rule_id IN (SELECT id FROM rules WHERE class = 'stream') AND `+where, args,
		func(rows *sql.Rows) error {
			var st rules.RuleState
			var held sql.NullString
			if err := rows.Scan(&st.RuleID, &st.Symbol, &st.Active, &held); err != nil {
				return err
			}
			if held.Valid {
				st.Held = condition.Frame{}
				if err := json.Unmarshal([]byte(held.String), &st.Held); err != nil {
					return fmt.Errorf("held of rule %s on %s: %w", st.RuleID, st.Symbol, err)
				}
			}
			out = append(out, st)
			return nil
		})
	return out, err
}

func (s *Store) loadSymbols(ctx context.Context, where string, args []any) ([]domain.SymbolState, error) {
	var out []domain.SymbolState
	err := s.each(ctx, "last ticks", `SELECT symbol, last_tick_ts, last_price FROM symbol_state WHERE `+where+` ORDER BY symbol`, args,
		func(rows *sql.Rows) error {
			var st domain.SymbolState
			var ts int64
			if err := rows.Scan(&st.Symbol, &ts, &st.LastPrice); err != nil {
				return err
			}
			st.LastTick = time.Unix(0, ts).UTC()
			out = append(out, st)
			return nil
		})
	return out, err
}

func (s *Store) loadBars(ctx context.Context, where string, args []any) ([]domain.Candle, error) {
	var out []domain.Candle
	err := s.each(ctx, "bars", `
		SELECT symbol, "interval", start, open, high, low, close FROM bars WHERE `+where+` ORDER BY symbol, "interval", start`, args,
		func(rows *sql.Rows) error {
			var c domain.Candle
			var start int64
			b := &c.Bar
			if err := rows.Scan(&c.Symbol, &c.Interval, &start, &b.Open, &b.High, &b.Low, &b.Close); err != nil {
				return err
			}
			b.Start = time.Unix(0, start).UTC()
			out = append(out, c)
			return nil
		})
	return out, err
}
