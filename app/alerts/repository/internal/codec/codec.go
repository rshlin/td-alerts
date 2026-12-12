// Package codec converts alerts to and from their stored columns, the same for
// every adapter.
package codec

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
)

// ScanAlerts reads the user's alerts from rows of alert_id, rule_id, symbol,
// triggered_at, detected_at and "values", and closes rows.
func ScanAlerts(rows *sql.Rows, userID string) ([]domain.Alert, error) {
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

// MarshalValues writes Values and Text as one JSON object, the API's values.
func MarshalValues(a domain.Alert) ([]byte, error) {
	if len(a.Text) == 0 {
		return json.Marshal(a.Values)
	}
	all := make(map[string]any, len(a.Values)+len(a.Text))
	for k, v := range a.Values {
		all[string(k)] = v
	}
	for k, v := range a.Text {
		if _, dup := all[k]; dup {
			return nil, fmt.Errorf("text value %q is also an operand value", k)
		}
		all[k] = v
	}
	return json.Marshal(all)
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

// Detected is the stored detected_at of a: truncated to microseconds, the
// precision the API prints, so a `since` taken from a response matches it.
func Detected(a domain.Alert) int64 {
	return a.DetectedAt.Truncate(time.Microsecond).UnixNano()
}

var (
	minTime = time.Unix(0, math.MinInt64)
	maxTime = time.Unix(0, math.MaxInt64)
)

// Nanos converts t to the stored unit. Times before the storable range become the
// smallest value; ok is false for times after it, which no alert can reach.
func Nanos(t time.Time) (n int64, ok bool) {
	switch {
	case t.IsZero() || t.Before(minTime):
		return math.MinInt64, true
	case t.After(maxTime):
		return 0, false
	}
	return t.UnixNano(), true
}
