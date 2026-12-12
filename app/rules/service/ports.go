// Package service holds the rule scenarios: create, list and delete.
package service

import (
	"context"

	"td-alerts/app/rules/domain"
)

// Engine applies a rule change to the stream engine. It takes the engine lock,
// calls persist, and changes its index only if persist succeeded, so the index
// never runs ahead of the database.
type Engine interface {
	Change(ctx context.Context, change domain.Change, persist func(context.Context) error) error
}

// OnChange is called after a change succeeded; it wakes the daily and news workers.
type OnChange func()
