// Package postgres stores the daily cursors (the last daily candle checked for a
// rule on a symbol) in Postgres.
//
// Contract: every write of a per-rule row skips rules that no longer exist. Unlike
// SQLite, Postgres does not serialise writers, so a rule can be deleted while a
// commit is in flight: the cursor insert guards with WHERE EXISTS (… FOR KEY SHARE),
// which waits for a concurrent delete and then sees the rule gone.
//
// Fencing (several instances): with WithFence, a commit first asks the fence which of its symbols
// this instance no longer owns, drops every row of those symbols, writes the rest and returns
// cluster ErrFenced naming them, so a moved symbol's cursor, state and alerts stay as the new owner
// finds them.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	alerts "td-alerts/app/alerts/domain"
	alertspg "td-alerts/app/alerts/repository/postgres"
	clusterdomain "td-alerts/app/cluster/domain"
	cluster "td-alerts/app/cluster/service"
	"td-alerts/app/daily/domain"
	"td-alerts/app/daily/service"
	rulesdomain "td-alerts/app/rules/domain"
	rulespg "td-alerts/app/rules/repository/postgres"
)

// Store implements the daily service's LiveStore over the shared database.
type Store struct {
	write, read *sql.DB
	fence       cluster.Fence[*sql.Tx]
}

var _ service.LiveStore = (*Store)(nil)

// Option configures the store.
type Option func(*Store)

// WithFence makes every commit write only the rows of symbols that f reports owned. Without it (nil,
// a single instance) every row is written.
func WithFence(f cluster.Fence[*sql.Tx]) Option { return func(s *Store) { s.fence = f } }

// NewStore returns a Store over the write and read pools (the same pool on Postgres).
func NewStore(write, read *sql.DB, opts ...Option) *Store {
	s := &Store{write: write, read: read}
	for _, o := range opts {
		o(s)
	}
	return s
}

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
// are skipped. Rows of a symbol the fence reports not owned are skipped too, and the commit then
// returns cluster ErrFenced naming those symbols.
func (s *Store) Commit(ctx context.Context, c domain.Commit) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.write.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("commit daily pass: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var fenced []string
	if s.fence != nil {
		if fenced, err = s.fence(ctx, tx, symbolsOf(c)); err != nil {
			return fmt.Errorf("commit daily pass: fence: %w", err)
		}
		c = without(c, fenced)
	}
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
	if len(fenced) > 0 {
		return fmt.Errorf("commit daily pass: %w", clusterdomain.ErrFenced{Symbols: fenced})
	}
	return nil
}

// symbolsOf returns the distinct symbols c writes rows of.
func symbolsOf(c domain.Commit) []string {
	var out []string
	add := func(sym string) {
		if !slices.Contains(out, sym) {
			out = append(out, sym)
		}
	}
	for _, a := range c.Alerts {
		add(a.Symbol)
	}
	for _, st := range c.States {
		add(st.Symbol)
	}
	for _, cur := range c.Cursors {
		add(cur.Symbol)
	}
	return out
}

// without returns c without the rows of the given symbols.
func without(c domain.Commit, symbols []string) domain.Commit {
	if len(symbols) == 0 {
		return c
	}
	drop := func(sym string) bool { return slices.Contains(symbols, sym) }
	return domain.Commit{
		Alerts:  slices.DeleteFunc(slices.Clone(c.Alerts), func(a alerts.Alert) bool { return drop(a.Symbol) }),
		States:  slices.DeleteFunc(slices.Clone(c.States), func(st rulesdomain.RuleState) bool { return drop(st.Symbol) }),
		Cursors: slices.DeleteFunc(slices.Clone(c.Cursors), func(cur domain.Cursor) bool { return drop(cur.Symbol) }),
	}
}
