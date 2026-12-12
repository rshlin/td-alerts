// Package postgres stores the news ids seen per rule and symbol in Postgres.
//
// Contract: as in the SQLite adapter, every write of a per-rule row skips rules that
// no longer exist. Postgres does not serialise writers, so the guard takes a key-share
// lock on the rule (WHERE EXISTS (… FOR KEY SHARE)): a delete in flight makes the
// insert wait, and once it commits the row is skipped instead of failing the foreign key.
//
// Fencing (several instances): with WithFence, a commit first asks the fence which of its symbols
// this instance no longer owns, drops every row of those symbols, writes the rest and returns
// cluster ErrFenced naming them, so a moved symbol's news rows and alerts stay as the new owner
// finds them.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	alerts "td-alerts/app/alerts/domain"
	alertspg "td-alerts/app/alerts/repository/postgres"
	clusterdomain "td-alerts/app/cluster/domain"
	cluster "td-alerts/app/cluster/service"
	"td-alerts/app/news/domain"
	"td-alerts/app/news/service"
	rulesdomain "td-alerts/app/rules/domain"
)

// Store implements the news service's Store over the shared database.
type Store struct {
	write, read *sql.DB
	fence       cluster.Fence[*sql.Tx]
}

var _ service.Store = (*Store)(nil)

// Option configures the store.
type Option func(*Store)

// WithFence makes every commit write only the rows of symbols that f reports owned. Without it (nil,
// a single instance) every row is written.
func WithFence(f cluster.Fence[*sql.Tx]) Option { return func(s *Store) { s.fence = f } }

// NewStore returns a Store over the writer and the read pool (on Postgres the same pool).
func NewStore(write, read *sql.DB, opts ...Option) *Store {
	s := &Store{write: write, read: read}
	for _, o := range opts {
		o(s)
	}
	return s
}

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
// meanwhile are skipped. A decided id that was in the baseline loses its baseline flag. Rows of a
// symbol the fence reports not owned are skipped too, and the commit then returns cluster ErrFenced
// naming those symbols.
func (s *Store) Commit(ctx context.Context, c domain.Commit) error {
	ctx = context.WithoutCancel(ctx)
	tx, err := s.write.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("commit news step: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var fenced []string
	if s.fence != nil {
		if fenced, err = s.fence(ctx, tx, symbolsOf(c)); err != nil {
			return fmt.Errorf("commit news step: fence: %w", err)
		}
		c = without(c, fenced)
	}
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
	if len(fenced) > 0 {
		return fmt.Errorf("commit news step: %w", clusterdomain.ErrFenced{Symbols: fenced})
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
	for _, b := range c.Baselines {
		add(b.Symbol)
	}
	for _, m := range c.Seen {
		add(m.Symbol)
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
		Alerts:    slices.DeleteFunc(slices.Clone(c.Alerts), func(a alerts.Alert) bool { return drop(a.Symbol) }),
		Baselines: slices.DeleteFunc(slices.Clone(c.Baselines), func(b domain.Baseline) bool { return drop(b.Symbol) }),
		Seen:      slices.DeleteFunc(slices.Clone(c.Seen), func(m domain.Mark) bool { return drop(m.Symbol) }),
	}
}
