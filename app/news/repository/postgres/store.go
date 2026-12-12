// Package postgres stores the news ids seen per rule and symbol in Postgres.
//
// Contract: as in the SQLite adapter, every write of a per-rule row skips rules that
// no longer exist. Postgres does not serialise writers, so the guard takes a key-share
// lock on the rule (WHERE EXISTS (… FOR KEY SHARE)): a delete in flight makes the
// insert wait, and once it commits the row is skipped instead of failing the foreign key.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	alertspg "td-alerts/app/alerts/repository/postgres"
	"td-alerts/app/news/domain"
	"td-alerts/app/news/service"
	rulesdomain "td-alerts/app/rules/domain"
)

// Store implements the news service's Store over the shared database.
type Store struct{ write, read *sql.DB }

var _ service.Store = (*Store)(nil)

// NewStore returns a Store over the writer and the read pool (on Postgres the same pool).
func NewStore(write, read *sql.DB) *Store { return &Store{write: write, read: read} }

// DailyRules returns every daily rule of every user (news rules are daily), oldest first.
func (s *Store) DailyRules(ctx context.Context) ([]rulesdomain.Rule, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT id, user_id, symbols, condition, created_at FROM rules WHERE class = $1 ORDER BY created_at, seq`,
		string(rulesdomain.ClassDaily))
	if err != nil {
		return nil, fmt.Errorf("query daily rules: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []rulesdomain.Rule
	for rows.Next() {
		r := rulesdomain.Rule{Class: rulesdomain.ClassDaily}
		var symbols, cond string
		var created int64
		if err := rows.Scan(&r.ID, &r.UserID, &symbols, &cond, &created); err != nil {
			return nil, fmt.Errorf("scan daily rule: %w", err)
		}
		if err := json.Unmarshal([]byte(symbols), &r.Symbols); err != nil {
			return nil, fmt.Errorf("decode symbols of rule %s: %w", r.ID, err)
		}
		r.Condition = json.RawMessage(cond)
		r.CreatedAt = time.Unix(0, created).UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query daily rules: %w", err)
	}
	return out, nil
}

// Progress returns the stored baseline and decided ids of each given rule on symbol that has any.
func (s *Store) Progress(ctx context.Context, symbol string, ruleIDs []string) (map[string]domain.Progress, error) {
	out := make(map[string]domain.Progress, len(ruleIDs))
	if len(ruleIDs) == 0 {
		return out, nil
	}
	rows, err := s.read.QueryContext(ctx,
		`SELECT rule_id, id, baseline FROM news WHERE symbol = $1 AND rule_id = ANY($2)`, symbol, ruleIDs)
	if err != nil {
		return nil, fmt.Errorf("news progress on %s: %w", symbol, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rule, id string
		var baseline bool
		if err := rows.Scan(&rule, &id, &baseline); err != nil {
			return nil, fmt.Errorf("news progress on %s: %w", symbol, err)
		}
		p, ok := out[rule]
		if !ok {
			p = domain.Progress{Baseline: map[string]bool{}, Seen: map[string]bool{}}
		}
		switch {
		case id == "":
			p.Taken = true
		case baseline:
			p.Baseline[id] = true
		default:
			p.Seen[id] = true
		}
		out[rule] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("news progress on %s: %w", symbol, err)
	}
	return out, nil
}

// Commit writes the alerts, the baselines and the decided ids of one news step in one transaction.
// It is not cancelled with ctx, so a step that has decided is written whole. Rows of a rule deleted
// meanwhile are skipped. A decided id that was in the baseline loses its baseline flag.
func (s *Store) Commit(ctx context.Context, c domain.Commit) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.write.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("commit news step: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := alertspg.Insert(ctx, tx, c.Alerts...); err != nil {
		return fmt.Errorf("commit news step: %w", err)
	}
	for _, b := range c.Baselines {
		// The empty id is the "baseline taken" marker, written even when the list was empty.
		for _, id := range append([]string{""}, b.IDs...) {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO news (rule_id, symbol, id, baseline)
				SELECT $1, $2, $3, TRUE WHERE EXISTS (SELECT 1 FROM rules WHERE id = $1 FOR KEY SHARE)
				ON CONFLICT (rule_id, symbol, id) DO NOTHING`,
				b.RuleID, b.Symbol, id,
			); err != nil {
				return fmt.Errorf("commit news step: baseline of rule %s on %s: %w", b.RuleID, b.Symbol, err)
			}
		}
	}
	for _, m := range c.Seen {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO news (rule_id, symbol, id, baseline)
			SELECT $1, $2, $3, FALSE WHERE EXISTS (SELECT 1 FROM rules WHERE id = $1 FOR KEY SHARE)
			ON CONFLICT (rule_id, symbol, id) DO UPDATE SET baseline = FALSE`,
			m.RuleID, m.Symbol, m.ID,
		); err != nil {
			return fmt.Errorf("commit news step: id %s of rule %s on %s: %w", m.ID, m.RuleID, m.Symbol, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit news step: %w", err)
	}
	return nil
}
