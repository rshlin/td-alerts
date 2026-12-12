package service

import (
	"context"
	"fmt"

	"td-alerts/app/rules/domain"
)

// RemoteStore reads rules across users for remote changes. It reads from the
// primary: a replica could miss a rule another instance just stored.
type RemoteStore interface {
	// Lookup returns the rule with this id; ok is false when it is not stored.
	Lookup(ctx context.Context, ruleID string) (rule domain.Rule, ok bool, err error)
	// All returns every stored rule.
	All(ctx context.Context) ([]domain.Rule, error)
}

// RemoteEngine applies rule changes that another instance already stored.
type RemoteEngine interface {
	// ApplyRemote creates or deletes one rule in the index, idempotently.
	ApplyRemote(change domain.Change) error
	// Resync makes the index equal to the rules load returns, under the engine lock.
	Resync(ctx context.Context, load func(context.Context) ([]domain.Rule, error)) error
}

// Remote brings rule changes made on other instances into this one: the rules
// LISTEN worker calls Changed for each notification, and Resync periodically and
// after each reconnect. Both run onChange, as a local change does, so the daily
// and news workers and the live feed reload.
type Remote struct {
	store    RemoteStore
	engine   RemoteEngine
	onChange OnChange
}

// NewRemote returns the remote change applier.
func NewRemote(store RemoteStore, engine RemoteEngine, onChange OnChange) *Remote {
	return &Remote{store: store, engine: engine, onChange: onChange}
}

// Changed applies the notification for ruleID: the rule is loaded and created
// when stored, and deleted from the index when not.
func (r *Remote) Changed(ctx context.Context, ruleID string) error {
	rule, ok, err := r.store.Lookup(ctx, ruleID)
	if err != nil {
		return fmt.Errorf("remote change of rule %s: %w", ruleID, err)
	}
	change := domain.Change{Kind: domain.ChangeDelete, Rule: domain.Rule{ID: ruleID}}
	if ok {
		change = domain.Change{Kind: domain.ChangeCreate, Rule: rule}
	}
	if err := r.engine.ApplyRemote(change); err != nil {
		return fmt.Errorf("remote change of rule %s: %w", ruleID, err)
	}
	r.onChange()
	return nil
}

// Resync makes the engine's rules equal to the stored ones.
func (r *Remote) Resync(ctx context.Context) error {
	if err := r.engine.Resync(ctx, r.store.All); err != nil {
		return fmt.Errorf("resync rules: %w", err)
	}
	r.onChange()
	return nil
}
