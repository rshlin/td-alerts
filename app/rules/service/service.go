package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/platform/apperr"
	"td-alerts/app/rules/domain"
)

// ErrNotFound is returned by a Store when the user has no such rule.
var ErrNotFound = errors.New("rule not found")

// Store persists rules. Every method is scoped by user, so one user never sees another's rule.
type Store interface {
	// Insert saves a new rule.
	Insert(ctx context.Context, rule domain.Rule) error
	// Get returns the user's rule, or ErrNotFound.
	Get(ctx context.Context, userID, ruleID string) (domain.Rule, error)
	// List returns the user's rules, oldest first; never nil.
	List(ctx context.Context, userID string) ([]domain.Rule, error)
	// Delete removes the user's rule, or returns ErrNotFound.
	Delete(ctx context.Context, userID, ruleID string) error
}

// Service creates, lists and deletes rules.
type Service struct {
	store    Store
	parser   *condition.Parser
	engine   Engine
	onChange OnChange
	now      func() time.Time
	newID    func() string
}

// New returns the rules service. now and newID are injected; engine applies each change around the
// store write, and onChange runs after a change succeeded.
func New(store Store, parser *condition.Parser, engine Engine, onChange OnChange, now func() time.Time, newID func() string) *Service {
	return &Service{store: store, parser: parser, engine: engine, onChange: onChange, now: now, newID: newID}
}

// Create validates the rule and stores it, returning its id. Invalid input is an apperr.Invalid
// error whose message names the offending path.
func (s *Service) Create(ctx context.Context, userID, name string, symbols []string, cond json.RawMessage) (string, error) {
	parsed, err := s.parser.Parse(cond)
	if err != nil {
		return "", apperr.New(apperr.Invalid, err.Error())
	}
	symbols, err = checkSymbols(symbols, parsed.Class())
	if err != nil {
		return "", err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, cond); err != nil {
		return "", apperr.Errorf(apperr.Invalid, "condition: %w", err)
	}
	rule := domain.Rule{
		ID: s.newID(), UserID: userID, Name: name, Symbols: symbols,
		Condition: compact.Bytes(), Class: parsed.Class(), CreatedAt: s.now(),
	}
	persist := func(ctx context.Context) error { return s.store.Insert(ctx, rule) }
	if err := s.engine.Change(ctx, domain.Change{Kind: domain.ChangeCreate, Rule: rule}, persist); err != nil {
		return "", fmt.Errorf("create rule: %w", err)
	}
	s.onChange()
	return rule.ID, nil
}

// checkSymbols removes duplicates keeping the first occurrence, and rejects empty symbols and
// EVAL: symbols in daily rules (they exist only on the tick stream).
func checkSymbols(symbols []string, class condition.Class) ([]string, error) {
	if len(symbols) == 0 {
		return nil, apperr.New(apperr.Invalid, "symbols: at least one symbol is required")
	}
	seen := make(map[string]bool, len(symbols))
	out := make([]string, 0, len(symbols))
	for i, sym := range symbols {
		if strings.TrimSpace(sym) == "" {
			return nil, apperr.Errorf(apperr.Invalid, "symbols[%d]: must not be empty or blank", i)
		}
		if class == condition.ClassDaily && strings.HasPrefix(sym, "EVAL:") {
			return nil, apperr.Errorf(apperr.Invalid,
				"symbols[%d]: %q is an EVAL: symbol, which exists only on the tick stream; this rule is daily (it uses 1day, field or news)", i, sym)
		}
		if !seen[sym] {
			seen[sym] = true
			out = append(out, sym)
		}
	}
	return out, nil
}

// List returns the user's rules, oldest first.
func (s *Service) List(ctx context.Context, userID string) ([]domain.Rule, error) {
	rules, err := s.store.List(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list rules of %s: %w", userID, err)
	}
	return rules, nil
}

// Delete removes the user's rule. A rule of another user is reported as not found.
func (s *Service) Delete(ctx context.Context, userID, ruleID string) error {
	rule, err := s.store.Get(ctx, userID, ruleID)
	if err != nil {
		return notFound("delete", userID, ruleID, err)
	}
	persist := func(ctx context.Context) error { return s.store.Delete(ctx, userID, ruleID) }
	if err := s.engine.Change(ctx, domain.Change{Kind: domain.ChangeDelete, Rule: rule}, persist); err != nil {
		return notFound("delete", userID, ruleID, err)
	}
	s.onChange()
	return nil
}

// Get returns the user's rule. A rule of another user is reported as not found.
func (s *Service) Get(ctx context.Context, userID, ruleID string) (domain.Rule, error) {
	rule, err := s.store.Get(ctx, userID, ruleID)
	if err != nil {
		return domain.Rule{}, notFound("get", userID, ruleID, err)
	}
	return rule, nil
}

func notFound(op, userID, ruleID string, err error) error {
	if errors.Is(err, ErrNotFound) {
		return apperr.Errorf(apperr.NotFound, "rule %q not found", ruleID)
	}
	return fmt.Errorf("%s rule %s of %s: %w", op, ruleID, userID, err)
}
