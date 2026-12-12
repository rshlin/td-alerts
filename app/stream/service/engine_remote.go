package service

import (
	"context"
	"time"

	"td-alerts/app/platform/apperr"
	rules "td-alerts/app/rules/domain"
)

// ApplyRemote applies a rule change that another instance already stored: it
// changes the index only, with nothing to persist. It is idempotent: creating a
// rule the engine has keeps its state, and deleting an unknown rule does nothing,
// so an instance's own notifications and repeated ones are harmless. A daily
// rule is not indexed. A delete uses only Change.Rule.ID.
func (e *Engine) ApplyRemote(change rules.Change) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch change.Kind {
	case rules.ChangeCreate:
		if _, exists := e.rules[change.Rule.ID]; exists {
			return nil
		}
		r, err := e.compile(change.Rule)
		if err != nil {
			return err
		}
		if r != nil {
			e.add(r)
		}
	case rules.ChangeDelete:
		if r, ok := e.rules[change.Rule.ID]; ok {
			e.remove(r)
		}
	default:
		return apperr.Errorf(apperr.Invalid, "unknown rule change kind %d", change.Kind)
	}
	return nil
}

// Resync makes the indexed rules equal to the stored ones: load reads every
// stored rule, and the engine adds the stream rules it lacks and removes the
// rules no longer stored; rules it has keep their state. load runs under the
// engine lock, as persist does in Change, so a local change cannot land between
// the read and the diff. A stored rule that does not compile is skipped, as in
// Restore; Restore or ApplyRemote reported it already.
func (e *Engine) Resync(ctx context.Context, load func(context.Context) ([]rules.Rule, error)) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	// The load runs under the engine lock: bound it so a slow database cannot stall every tick.
	loadCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stored, err := load(loadCtx)
	if err != nil {
		return err
	}
	keep := make(map[string]bool, len(stored))
	for _, def := range stored {
		keep[def.ID] = true
		if _, exists := e.rules[def.ID]; exists {
			continue
		}
		if r, err := e.compile(def); err == nil && r != nil {
			e.add(r)
		}
	}
	for id, r := range e.rules {
		if !keep[id] {
			e.remove(r)
		}
	}
	return nil
}
