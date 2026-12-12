// Package repository stores rules and their per-symbol state in SQLite.
//
// Contract for every repository that writes per-rule rows inside another
// module's transaction (SaveState here, alerts Insert, and the daily cursor and
// news writes): skip rows whose rule no longer exists. Workers commit without the
// engine lock, so a rule can be deleted mid-step; a plain insert would hit the
// foreign key and fail the commit, which stops the process.
package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"td-alerts/app/rules/domain"
)

// SaveState writes rule states inside the caller's transaction, replacing the
// previous state of each (rule, symbol). A state whose rule no longer exists is
// skipped: a worker may finish a step after the rule was deleted.
func SaveState(ctx context.Context, tx *sql.Tx, states ...domain.RuleState) error {
	for _, s := range states {
		var held sql.NullString
		if s.Held != nil {
			b, err := json.Marshal(s.Held)
			if err != nil {
				return fmt.Errorf("save state of rule %s on %s: %w", s.RuleID, s.Symbol, err)
			}
			held = sql.NullString{String: string(b), Valid: true}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO rule_state (rule_id, symbol, active, held)
			SELECT ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM rules WHERE id = ?)
			ON CONFLICT (rule_id, symbol) DO UPDATE SET
				active = excluded.active, held = excluded.held`,
			s.RuleID, s.Symbol, s.Active, held, s.RuleID,
		); err != nil {
			return fmt.Errorf("save state of rule %s on %s: %w", s.RuleID, s.Symbol, err)
		}
	}
	return nil
}
