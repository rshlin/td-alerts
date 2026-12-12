package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
)

// Store reads alerts through a read-only pool.
type Store struct{ db *sql.DB }

// NewStore returns a Store over db, normally the read pool.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// List returns the user's alerts with DetectedAt at or after since, ordered by
// DetectedAt and then by ID, so a page boundary is stable. A zero since means no
// lower bound. The comparison is exact in nanoseconds, against values stored
// truncated to microseconds.
func (s *Store) List(ctx context.Context, userID string, since time.Time) ([]domain.Alert, error) {
	from, ok := nanos(since)
	if !ok {
		return []domain.Alert{}, nil // after the last storable time: nothing can match
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT alert_id, rule_id, symbol, triggered_at, detected_at, "values"
		FROM alerts WHERE user_id = ? AND detected_at >= ?
		ORDER BY detected_at, alert_id`, userID, from)
	if err != nil {
		return nil, fmt.Errorf("query alerts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	alerts := []domain.Alert{}
	for rows.Next() {
		a := domain.Alert{UserID: userID}
		var triggered, detected int64
		var values string
		if err := rows.Scan(&a.ID, &a.RuleID, &a.Symbol, &triggered, &detected, &values); err != nil {
			return nil, fmt.Errorf("scan alert: %w", err)
		}
		a.TriggeredAt, a.DetectedAt = time.Unix(0, triggered).UTC(), time.Unix(0, detected).UTC()
		if err := unmarshalValues([]byte(values), &a); err != nil {
			return nil, fmt.Errorf("alert %s: values: %w", a.ID, err)
		}
		alerts = append(alerts, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read alerts: %w", err)
	}
	return alerts, nil
}

// unmarshalValues splits the stored values object into the numbers (Values) and the strings (Text).
func unmarshalValues(raw []byte, a *domain.Alert) error {
	var all map[string]any
	if err := json.Unmarshal(raw, &all); err != nil {
		return err
	}
	if all == nil {
		return nil
	}
	a.Values = make(map[condition.OperandKey]float64, len(all))
	for k, v := range all {
		switch v := v.(type) {
		case float64:
			a.Values[condition.OperandKey(k)] = v
		case string:
			if a.Text == nil {
				a.Text = map[string]string{}
			}
			a.Text[k] = v
		default:
			return fmt.Errorf("%q is neither a number nor a string", k)
		}
	}
	return nil
}

var (
	minTime = time.Unix(0, math.MinInt64)
	maxTime = time.Unix(0, math.MaxInt64)
)

// nanos converts t to the stored unit. Times before the storable range become the
// smallest value; ok is false for times after it, which no alert can reach.
func nanos(t time.Time) (n int64, ok bool) {
	switch {
	case t.IsZero() || t.Before(minTime):
		return math.MinInt64, true
	case t.After(maxTime):
		return 0, false
	}
	return t.UnixNano(), true
}
