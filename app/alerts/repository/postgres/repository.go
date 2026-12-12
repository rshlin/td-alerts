// Package postgres stores alerts in Postgres.
package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/alerts/repository/internal/codec"
)

// insertLock is the advisory lock that serialises alert inserts across sessions.
const insertLock = 7134001

// Insert adds alerts inside the caller's transaction, so that they commit together
// with the state that produced them. An alert whose rule no longer exists is
// skipped: a worker may finish a step after the rule was deleted. The check locks
// the rule row (FOR KEY SHARE), so a delete in flight is waited for and then the
// alert is skipped, as on SQLite, whose writers are serialised. DetectedAt is
// stored truncated to microseconds, the precision the API prints, so a `since`
// taken from a response matches the stored value. A stored DetectedAt is never lower
// than one already stored: workers stamp before their transaction commits, so a
// stamp can be older than an alert that committed first, and a client polling with
// `since` would miss it. Raising it to the latest stored value makes commit order
// equal detected_at order.
//
// Committers do not serialise on Postgres, so Insert takes a transaction-scoped
// advisory lock first, held until the caller commits, and reads the latest value in
// a separate statement after it: under READ COMMITTED that statement sees every
// commit made before the lock was granted. The lock is shared by all instances on
// the database.
func Insert(ctx context.Context, tx *sql.Tx, alerts ...domain.Alert) error {
	if len(alerts) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, insertLock); err != nil {
		return fmt.Errorf("insert alerts: lock: %w", err)
	}
	var latest int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(detected_at), 0) FROM alerts`).Scan(&latest); err != nil {
		return fmt.Errorf("insert alerts: latest detected_at: %w", err)
	}
	for _, a := range alerts {
		values, err := codec.MarshalValues(a)
		if err != nil {
			return fmt.Errorf("insert alert %s: %w", a.ID, err)
		}
		detected := max(codec.Detected(a), latest)
		res, err := tx.ExecContext(ctx, `
			INSERT INTO alerts (alert_id, user_id, rule_id, symbol, triggered_at, detected_at, "values")
			SELECT $1::TEXT, $2::TEXT, $3::TEXT, $4::TEXT, $5::BIGINT, $6::BIGINT, $7::TEXT
			WHERE EXISTS (SELECT 1 FROM rules WHERE id = $3 FOR KEY SHARE)`,
			a.ID, a.UserID, a.RuleID, a.Symbol, a.TriggeredAt.UnixNano(), detected, string(values),
		)
		if err != nil {
			return fmt.Errorf("insert alert %s: %w", a.ID, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return fmt.Errorf("insert alert %s: %w", a.ID, err)
		} else if n == 1 {
			latest = detected
		}
	}
	return nil
}
