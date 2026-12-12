// Package repository stores alerts in SQLite.
package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"td-alerts/app/alerts/domain"
)

// Insert adds alerts inside the caller's transaction, so that they commit together
// with the state that produced them. An alert whose rule no longer exists is
// skipped: a worker may finish a step after the rule was deleted. DetectedAt is
// stored truncated to microseconds, the precision the API prints, so a `since`
// taken from a response matches the stored value.
func Insert(ctx context.Context, tx *sql.Tx, alerts ...domain.Alert) error {
	for _, a := range alerts {
		values, err := json.Marshal(a.Values)
		if err != nil {
			return fmt.Errorf("insert alert %s: %w", a.ID, err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO alerts (alert_id, user_id, rule_id, symbol, triggered_at, detected_at, "values")
			SELECT ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM rules WHERE id = ?)`,
			a.ID, a.UserID, a.RuleID, a.Symbol, a.TriggeredAt.UnixNano(), a.DetectedAt.Truncate(time.Microsecond).UnixNano(), string(values), a.RuleID,
		); err != nil {
			return fmt.Errorf("insert alert %s: %w", a.ID, err)
		}
	}
	return nil
}
