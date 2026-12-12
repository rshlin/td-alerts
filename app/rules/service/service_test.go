package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/platform/apperr"
	"td-alerts/app/rules/domain"
)

type memStore struct {
	rules []domain.Rule
	fail  error
}

func (m *memStore) Insert(_ context.Context, r domain.Rule) error {
	if m.fail != nil {
		return m.fail
	}
	m.rules = append(m.rules, r)
	return nil
}

func (m *memStore) Get(_ context.Context, user, id string) (domain.Rule, error) {
	for _, r := range m.rules {
		if r.UserID == user && r.ID == id {
			return r, nil
		}
	}
	return domain.Rule{}, ErrNotFound
}

func (m *memStore) List(_ context.Context, user string) ([]domain.Rule, error) {
	out := []domain.Rule{}
	for _, r := range m.rules {
		if r.UserID == user {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memStore) Delete(_ context.Context, user, id string) error {
	for i, r := range m.rules {
		if r.UserID == user && r.ID == id {
			m.rules = slices.Delete(m.rules, i, i+1)
			return nil
		}
	}
	return ErrNotFound
}

// recordingEngine records changes and, like the real engine, skips the index when persist fails.
type recordingEngine struct{ applied []domain.Change }

func (e *recordingEngine) Change(ctx context.Context, c domain.Change, persist func(context.Context) error) error {
	if err := persist(ctx); err != nil {
		return err
	}
	e.applied = append(e.applied, c)
	return nil
}

func newService(t *testing.T) (*Service, *memStore, *recordingEngine, *int) {
	t.Helper()
	catalog, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	store, engine, woken, n := &memStore{}, &recordingEngine{}, new(int), 0
	newID := func() string { n++; return string(rune('a' + n)) }
	svc := New(store, condition.NewParser(catalog), engine, func() { *woken++ },
		func() time.Time { return time.Unix(100, 0) }, newID)
	return svc, store, engine, woken
}

const price = `{"left":{"price":{}},"op":"gt","right":{"value":1}}`

func TestCreateStoresRuleAndNotifiesEngine(t *testing.T) {
	svc, store, engine, woken := newService(t)
	id, err := svc.Create(context.Background(), "u", "n", []string{"A", "B", "A"}, json.RawMessage(" "+price+" "))
	if err != nil {
		t.Fatal(err)
	}
	want := domain.Rule{ID: id, UserID: "u", Name: "n", Symbols: []string{"A", "B"},
		Condition: json.RawMessage(price), Class: domain.ClassStream, CreatedAt: time.Unix(100, 0)}
	if len(store.rules) != 1 || !slices.Equal(store.rules[0].Symbols, want.Symbols) || string(store.rules[0].Condition) != price ||
		store.rules[0].Class != want.Class || !store.rules[0].CreatedAt.Equal(want.CreatedAt) || store.rules[0].ID != id {
		t.Errorf("stored = %+v, want %+v", store.rules, want)
	}
	if len(engine.applied) != 1 || engine.applied[0].Kind != domain.ChangeCreate || engine.applied[0].Rule.ID != id {
		t.Errorf("engine got %+v, want one create of %s", engine.applied, id)
	}
	if *woken != 1 {
		t.Errorf("onChange called %d times, want 1", *woken)
	}
}

func TestCreateRejectsInvalidInput(t *testing.T) {
	daily := `{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"lt","right":{"value":30}}`
	tests := []struct {
		name    string
		symbols []string
		cond    string
		want    string
	}{
		{"no symbols", nil, price, "symbols: at least one symbol is required"},
		{"empty symbol", []string{"A", ""}, price, "symbols[1]: must not be empty"},
		{"blank symbol", []string{"  "}, price, "symbols[0]: must not be empty or blank"},
		{"EVAL in daily", []string{"EVAL:X"}, daily, "symbols[0]"},
		{"bad condition", []string{"A"}, `{"left":{"price":{}},"op":"gt"}`, "condition.right: missing"},
		{"not JSON", []string{"A"}, `{`, "condition: not valid JSON"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, store, engine, woken := newService(t)
			_, err := svc.Create(context.Background(), "u", "", tt.symbols, json.RawMessage(tt.cond))
			if !errors.Is(err, apperr.Invalid) || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want invalid containing %q", err, tt.want)
			}
			if len(store.rules)+len(engine.applied)+*woken != 0 {
				t.Error("an invalid rule reached the store, the engine or onChange")
			}
		})
	}
}

func TestCreateFailureKeepsEngineAndOnChangeQuiet(t *testing.T) {
	svc, store, engine, woken := newService(t)
	store.fail = errors.New("disk full")
	if _, err := svc.Create(context.Background(), "u", "", []string{"A"}, json.RawMessage(price)); err == nil {
		t.Fatal("want an error")
	}
	if len(engine.applied) != 0 || *woken != 0 {
		t.Error("engine or onChange ran after a failed write")
	}
}

func TestDeleteIsScopedByUser(t *testing.T) {
	svc, store, engine, woken := newService(t)
	ctx := context.Background()
	id, err := svc.Create(ctx, "u1", "", []string{"A"}, json.RawMessage(price))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Delete(ctx, "u2", id); !errors.Is(err, apperr.NotFound) {
		t.Errorf("another user's delete = %v, want not found", err)
	}
	if len(store.rules) != 1 {
		t.Fatal("rule was deleted by another user")
	}
	if err := svc.Delete(ctx, "u1", id); err != nil {
		t.Fatal(err)
	}
	last := engine.applied[len(engine.applied)-1]
	if len(store.rules) != 0 || last.Kind != domain.ChangeDelete || last.Rule.ID != id || last.Rule.UserID != "u1" || *woken != 2 {
		t.Errorf("after delete: stored %d, last change %+v, woken %d", len(store.rules), last, *woken)
	}
	if err := svc.Delete(ctx, "u1", id); !errors.Is(err, apperr.NotFound) {
		t.Errorf("second delete = %v, want not found", err)
	}
}

func TestGetIsScopedByUser(t *testing.T) {
	svc, _, _, _ := newService(t)
	ctx := context.Background()
	id, err := svc.Create(ctx, "u1", "", []string{"A"}, json.RawMessage(price))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := svc.Get(ctx, "u1", id); err != nil || got.ID != id || got.UserID != "u1" {
		t.Errorf("Get = %+v, %v; want the rule", got, err)
	}
	for _, tt := range []struct{ user, id string }{{"u2", id}, {"u1", "nope"}} {
		if _, err := svc.Get(ctx, tt.user, tt.id); !errors.Is(err, apperr.NotFound) {
			t.Errorf("Get(%s, %s) = %v, want not found", tt.user, tt.id, err)
		}
	}
}
