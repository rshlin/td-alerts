package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"td-alerts/app/rules/domain"
	"td-alerts/app/rules/service"
)

// Store keeps rules in the rules table. Writes go through the single writer pool, reads through
// the read-only pool.
type Store struct{ write, read *sql.DB }

var _ service.Store = (*Store)(nil)

// NewStore returns a Store over the writer and the read-only pools.
func NewStore(write, read *sql.DB) *Store { return &Store{write: write, read: read} }

// Insert saves a new rule.
func (s *Store) Insert(ctx context.Context, r domain.Rule) error {
	symbols, err := json.Marshal(r.Symbols)
	if err != nil {
		return fmt.Errorf("encode symbols: %w", err)
	}
	if _, err := s.write.ExecContext(ctx,
		`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.UserID, r.Name, string(symbols), string(r.Condition), string(r.Class), r.CreatedAt.UnixNano()); err != nil {
		return fmt.Errorf("insert rule %s: %w", r.ID, err)
	}
	return nil
}

const columns = `id, user_id, name, symbols, condition, class, created_at`

// Get returns the user's rule, or service.ErrNotFound.
func (s *Store) Get(ctx context.Context, userID, ruleID string) (domain.Rule, error) {
	row := s.read.QueryRowContext(ctx, `SELECT `+columns+` FROM rules WHERE user_id = ? AND id = ?`, userID, ruleID)
	r, err := scan(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Rule{}, service.ErrNotFound
	}
	return r, err
}

// List returns the user's rules, oldest first.
func (s *Store) List(ctx context.Context, userID string) ([]domain.Rule, error) {
	rows, err := s.read.QueryContext(ctx,
		`SELECT `+columns+` FROM rules WHERE user_id = ? ORDER BY created_at, rowid`, userID)
	if err != nil {
		return nil, fmt.Errorf("query rules: %w", err)
	}
	defer func() { _ = rows.Close() }()
	rules := []domain.Rule{}
	for rows.Next() {
		r, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("query rules: %w", err)
	}
	return rules, nil
}

// Delete removes the user's rule; its state, cursors and news rows go with it by cascade.
func (s *Store) Delete(ctx context.Context, userID, ruleID string) error {
	res, err := s.write.ExecContext(ctx, `DELETE FROM rules WHERE user_id = ? AND id = ?`, userID, ruleID)
	if err != nil {
		return fmt.Errorf("delete rule %s: %w", ruleID, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("delete rule %s: %w", ruleID, err)
	} else if n == 0 {
		return service.ErrNotFound
	}
	return nil
}

func scan(scan func(...any) error) (domain.Rule, error) {
	var r domain.Rule
	var symbols, cond, class string
	var created int64
	if err := scan(&r.ID, &r.UserID, &r.Name, &symbols, &cond, &class, &created); err != nil {
		return domain.Rule{}, fmt.Errorf("scan rule: %w", err)
	}
	if err := json.Unmarshal([]byte(symbols), &r.Symbols); err != nil {
		return domain.Rule{}, fmt.Errorf("decode symbols of rule %s: %w", r.ID, err)
	}
	r.Condition = json.RawMessage(cond)
	r.Class = domain.Class(class)
	r.CreatedAt = time.Unix(0, created).UTC()
	return r, nil
}
