// Package postgres stores rules and their per-symbol state in Postgres.
//
// Contract for every repository that writes per-rule rows inside another
// module's transaction (SaveState here, alerts Insert, and the daily cursor and
// news writes): skip rows whose rule no longer exists. Workers commit without the
// engine lock, so a rule can be deleted mid-step; a plain insert would hit the
// foreign key and fail the commit, which stops the process.
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"td-alerts/app/rules/domain"
)

// SaveState writes rule states inside the caller's transaction, replacing the
// previous state of each (rule, symbol). A state whose rule no longer exists is
// skipped: a worker may finish a step after the rule was deleted. Postgres does not
// serialise writers, so the existence check takes FOR KEY SHARE on the rule: a
// concurrent delete either waits for this commit (and cascades the state away) or
// commits first, and then the row is skipped instead of failing the foreign key.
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
			SELECT $1::text, $2::text, $3::boolean, $4::text
			WHERE EXISTS (SELECT 1 FROM rules WHERE id = $1 FOR KEY SHARE)
			ON CONFLICT (rule_id, symbol) DO UPDATE SET
				active = excluded.active, held = excluded.held`,
			s.RuleID, s.Symbol, s.Active, held,
		); err != nil {
			return fmt.Errorf("save state of rule %s on %s: %w", s.RuleID, s.Symbol, err)
		}
	}
	return nil
}
