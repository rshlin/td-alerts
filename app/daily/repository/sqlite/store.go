package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	alertslite "td-alerts/app/alerts/repository/sqlite"
	"td-alerts/app/daily/domain"
	"td-alerts/app/daily/service"
	rulesdomain "td-alerts/app/rules/domain"
	ruleslite "td-alerts/app/rules/repository/sqlite"
)

// Store implements the daily service's LiveStore over the shared database.
type Store struct{ write, read *sql.DB }

var _ service.LiveStore = (*Store)(nil)

// NewStore returns a Store over the single-connection writer and the read-only pool.
func NewStore(write, read *sql.DB) *Store { return &Store{write: write, read: read} }

// dateLayout is how daily_cursors.candle_date spells a candle's date.
const dateLayout = time.DateOnly

// DailyRules returns every daily rule of every user, oldest first.
func (s *Store) DailyRules(ctx context.Context) ([]rulesdomain.Rule, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT id, user_id, symbols, condition FROM rules WHERE class = ? ORDER BY created_at, rowid`, string(rulesdomain.ClassDaily))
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
	in := strings.Repeat(",?", len(ruleIDs))[1:]
	args := make([]any, 0, len(ruleIDs)+1)
	args = append(args, symbol)
	for _, id := range ruleIDs {
		args = append(args, id)
	}
	if err := s.each(ctx, `SELECT rule_id, active FROM rule_state WHERE symbol = ? AND rule_id IN (`+in+`)`, args,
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
	if err := s.each(ctx, `SELECT rule_id, candle_date FROM daily_cursors WHERE symbol = ? AND rule_id IN (`+in+`)`, args,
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
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := alertslite.Insert(ctx, tx, c.Alerts...); err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	if err := ruleslite.SaveState(ctx, tx, c.States...); err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	for _, cur := range c.Cursors {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO daily_cursors (rule_id, symbol, candle_date)
			SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM rules WHERE id = ?)
			ON CONFLICT (rule_id, symbol) DO UPDATE SET candle_date = excluded.candle_date`,
			cur.RuleID, cur.Symbol, cur.Date.UTC().Format(dateLayout), cur.RuleID,
		); err != nil {
			return fmt.Errorf("commit daily pass: cursor of rule %s on %s: %w", cur.RuleID, cur.Symbol, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	return nil
}
