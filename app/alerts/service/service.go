// Package service holds the alerts scenario: list a user's alerts since a time.
package service

import (
	"context"
	"fmt"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/platform/apperr"
	"td-alerts/app/platform/timefmt"
)

// Store reads stored alerts.
type Store interface {
	// List returns the user's alerts with DetectedAt at or after since, ordered by
	// DetectedAt and then by ID. A zero since means no lower bound.
	List(ctx context.Context, userID string, since time.Time) ([]domain.Alert, error)
}

// Service lists alerts.
type Service struct{ store Store }

// New returns the alerts service.
func New(store Store) *Service { return &Service{store: store} }

// List returns the user's alerts detected at or after since, oldest first. since is
// empty for all alerts, otherwise an RFC 3339 time, a date or unix seconds or
// milliseconds; anything else is an apperr.Invalid error naming the parameter.
func (s *Service) List(ctx context.Context, userID, since string) ([]domain.Alert, error) {
	var from time.Time
	if since != "" {
		t, err := timefmt.Parse(since)
		if err != nil {
			return nil, apperr.Errorf(apperr.Invalid, "since: %w", err)
		}
		from = t
	}
	alerts, err := s.store.List(ctx, userID, from)
	if err != nil {
		return nil, fmt.Errorf("list alerts of %s: %w", userID, err)
	}
	return alerts, nil
}
