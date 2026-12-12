package postgres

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

// Store keeps rules in the rules table of Postgres. Every insert and delete
// notifies the other instances on Channel, in the same transaction.
type Store struct{ write, read *sql.DB }

// Channel is the NOTIFY channel of rule changes; the payload is the rule id.
const Channel = "rules_changed"

var (
	_ service.Store       = (*Store)(nil)
	_ service.RemoteStore = (*Store)(nil)
)

// NewStore returns a Store that writes through write and reads through read.
func NewStore(write, read *sql.DB) *Store { return &Store{write: write, read: read} }

// Insert saves a new rule.
func (s *Store) Insert(ctx context.Context, r domain.Rule) error {
	symbols, err := json.Marshal(r.Symbols)
	if err != nil {
		return fmt.Errorf("encode symbols: %w", err)
	}
	err = s.notifying(ctx, r.ID, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			r.ID, r.UserID, r.Name, string(symbols), string(r.Condition), string(r.Class), r.CreatedAt.UnixNano())
		return err
	})
	if err != nil {
		return fmt.Errorf("insert rule %s: %w", r.ID, err)
	}
	return nil
}

// notifying runs write and NOTIFY Channel with ruleID in one transaction, so the
// notification is delivered exactly when the change commits.
func (s *Store) notifying(ctx context.Context, ruleID string, write func(*sql.Tx) error) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := write(tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_notify($1, $2)`, Channel, ruleID); err != nil {
		return err
	}
	return tx.Commit()
}

const columns = `id, user_id, name, symbols, condition, class, created_at`

// Get returns the user's rule, or service.ErrNotFound.
func (s *Store) Get(ctx context.Context, userID, ruleID string) (domain.Rule, error) {
	row := s.read.QueryRowContext(ctx, `SELECT `+columns+` FROM rules WHERE user_id = $1 AND id = $2`, userID, ruleID)
	r, err := scan(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Rule{}, service.ErrNotFound
	}
	return r, err
}

// List returns the user's rules, oldest first.
func (s *Store) List(ctx context.Context, userID string) ([]domain.Rule, error) {
	return s.query(ctx, s.read, `SELECT `+columns+` FROM rules WHERE user_id = $1 ORDER BY created_at, seq`, userID)
}

func (s *Store) query(ctx context.Context, db *sql.DB, query string, args ...any) ([]domain.Rule, error) {
	rows, err := db.QueryContext(ctx, query, args...)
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
	err := s.notifying(ctx, ruleID, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM rules WHERE user_id = $1 AND id = $2`, userID, ruleID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return service.ErrNotFound
		}
		return nil
	})
	if errors.Is(err, service.ErrNotFound) {
		return err
	}
	if err != nil {
		return fmt.Errorf("delete rule %s: %w", ruleID, err)
	}
	return nil
}

// Lookup returns the rule with this id, of any user; ok is false when it is not
// stored. It reads the primary, where the notifying commit already is.
func (s *Store) Lookup(ctx context.Context, ruleID string) (domain.Rule, bool, error) {
	row := s.write.QueryRowContext(ctx, `SELECT `+columns+` FROM rules WHERE id = $1`, ruleID)
	r, err := scan(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Rule{}, false, nil
	}
	if err != nil {
		return domain.Rule{}, false, err
	}
	return r, true, nil
}

// All returns every stored rule, oldest first, read from the primary.
func (s *Store) All(ctx context.Context) ([]domain.Rule, error) {
	return s.query(ctx, s.write, `SELECT `+columns+` FROM rules ORDER BY created_at, seq`)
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
