package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/alerts/repository/internal/codec"
)

// Store reads alerts.
type Store struct{ db *sql.DB }

// NewStore returns a Store over db, normally the read pool.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// List returns the user's alerts with DetectedAt at or after since, ordered by
// DetectedAt and then by ID, so a page boundary is stable; IDs compare bytewise as
// on SQLite, whatever the database's collation. A zero since means no
// lower bound. The comparison is exact in nanoseconds, against values stored
// truncated to microseconds.
func (s *Store) List(ctx context.Context, userID string, since time.Time) ([]domain.Alert, error) {
	from, ok := codec.Nanos(since)
	if !ok {
		return []domain.Alert{}, nil // after the last storable time: nothing can match
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT alert_id, rule_id, symbol, triggered_at, detected_at, "values"
		FROM alerts WHERE user_id = $1 AND detected_at >= $2
		ORDER BY detected_at, alert_id COLLATE "C"`, userID, from)
	if err != nil {
		return nil, fmt.Errorf("query alerts: %w", err)
	}
	return codec.ScanAlerts(rows, userID)
}
