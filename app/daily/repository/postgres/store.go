// Package postgres stores the daily cursors (the last daily candle checked for a
// rule on a symbol) in Postgres.
//
// Contract: every write of a per-rule row skips rules that no longer exist. Unlike
// SQLite, Postgres does not serialise writers, so a rule can be deleted while a
// commit is in flight: the cursor insert guards with WHERE EXISTS (… FOR KEY SHARE),
// which waits for a concurrent delete and then sees the rule gone.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	alertspg "td-alerts/app/alerts/repository/postgres"
	"td-alerts/app/daily/domain"
	"td-alerts/app/daily/service"
	rulesdomain "td-alerts/app/rules/domain"
	rulespg "td-alerts/app/rules/repository/postgres"
)

// Store implements the daily service's LiveStore over the shared database.
type Store struct{ write, read *sql.DB }

var _ service.LiveStore = (*Store)(nil)

// NewStore returns a Store over the write and read pools (the same pool on Postgres).
func NewStore(write, read *sql.DB) *Store { return &Store{write: write, read: read} }

// dateLayout is how daily_cursors.candle_date spells a candle's date.
const dateLayout = time.DateOnly

// DailyRules returns every daily rule of every user, oldest first.
func (s *Store) DailyRules(ctx context.Context) ([]rulesdomain.Rule, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT id, user_id, symbols, condition FROM rules WHERE class = $1 ORDER BY created_at, seq`, string(rulesdomain.ClassDaily))
	if err != nil {
		return nil, fmt.Errorf("query daily rules: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []rulesdomain.Rule
	for rows.Next() {
		r := rulesdomain.Rule{Class: rulesdomain.ClassDaily}
		var symbols, cond string
		if err := rows.Scan(&r.ID, &r.UserID, &symbols, &cond); err != nil {
			return nil, fmt.Errorf("scan daily rule: %w", err)
		}
		if err := json.Unmarshal([]byte(symbols), &r.Symbols); err != nil {
			return nil, fmt.Errorf("decode symbols of rule %s: %w", r.ID, err)
		}
		r.Condition = json.RawMessage(cond)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query daily rules: %w", err)
	}
	return out, nil
}

// Progress returns the active flag and the cursor of each given rule on symbol that has either.
func (s *Store) Progress(ctx context.Context, symbol string, ruleIDs []string) (map[string]domain.Progress, error) {
	out := make(map[string]domain.Progress, len(ruleIDs))
	if len(ruleIDs) == 0 {
		return out, nil
	}
	var in strings.Builder
	args := make([]any, 0, len(ruleIDs)+1)
	args = append(args, symbol)
	for i, id := range ruleIDs {
		if i > 0 {
			in.WriteByte(',')
		}
		in.WriteString("$" + strconv.Itoa(i+2))
		args = append(args, id)
	}
	if err := s.each(ctx, `SELECT rule_id, active FROM rule_state WHERE symbol = $1 AND rule_id IN (`+in.String()+`)`, args,
		func(scan func(...any) error) error {
			var id string
			var active bool
			if err := scan(&id, &active); err != nil {
				return err
			}
			p := out[id]
			p.Active = active
			out[id] = p
			return nil
		}); err != nil {
		return nil, fmt.Errorf("progress on %s: %w", symbol, err)
	}
	if err := s.each(ctx, `SELECT rule_id, candle_date FROM daily_cursors WHERE symbol = $1 AND rule_id IN (`+in.String()+`)`, args,
		func(scan func(...any) error) error {
			var id, date string
			if err := scan(&id, &date); err != nil {
				return err
			}
			d, err := time.Parse(dateLayout, date)
			if err != nil {
				return fmt.Errorf("cursor of rule %s: %w", id, err)
			}
			p := out[id]
			p.Cursor = d
			out[id] = p
			return nil
		}); err != nil {
		return nil, fmt.Errorf("progress on %s: %w", symbol, err)
	}
	return out, nil
}

// each runs a read query and calls row for every row.
func (s *Store) each(ctx context.Context, query string, args []any, row func(scan func(...any) error) error) error {
	rows, err := s.read.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := row(rows.Scan); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Commit writes the alerts, rule states and cursors of one pass in one transaction. It is not
// cancelled with ctx, so a pass that has decided is written whole. Rows of a rule deleted meanwhile
// are skipped.
func (s *Store) Commit(ctx context.Context, c domain.Commit) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.write.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := alertspg.Insert(ctx, tx, c.Alerts...); err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	if err := rulespg.SaveState(ctx, tx, c.States...); err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	for _, cur := range c.Cursors {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO daily_cursors (rule_id, symbol, candle_date)
			SELECT $1::text, $2::text, $3::text WHERE EXISTS (SELECT 1 FROM rules WHERE id = $1 FOR KEY SHARE)
			ON CONFLICT (rule_id, symbol) DO UPDATE SET candle_date = excluded.candle_date`,
			cur.RuleID, cur.Symbol, cur.Date.UTC().Format(dateLayout),
		); err != nil {
			return fmt.Errorf("commit daily pass: cursor of rule %s on %s: %w", cur.RuleID, cur.Symbol, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	return nil
}
