package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"td-alerts/app/rules/domain"
)

type remoteStore struct {
	rules []domain.Rule
	fail  error
}

func (s *remoteStore) Lookup(_ context.Context, id string) (domain.Rule, bool, error) {
	if s.fail != nil {
		return domain.Rule{}, false, s.fail
	}
	for _, r := range s.rules {
		if r.ID == id {
			return r, true, nil
		}
	}
	return domain.Rule{}, false, nil
}

func (s *remoteStore) All(context.Context) ([]domain.Rule, error) { return s.rules, s.fail }

type remoteEngine struct {
	changes []string
	synced  []string
}

func (e *remoteEngine) ApplyRemote(c domain.Change) error {
	kind := map[domain.ChangeKind]string{domain.ChangeCreate: "create ", domain.ChangeDelete: "delete "}[c.Kind]
	e.changes = append(e.changes, kind+c.Rule.ID)
	return nil
}

func (e *remoteEngine) Resync(ctx context.Context, load func(context.Context) ([]domain.Rule, error)) error {
	rules, err := load(ctx)
	if err != nil {
		return err
	}
	e.synced = nil
	for _, r := range rules {
		e.synced = append(e.synced, r.ID)
	}
	return nil
}

func TestRemoteChanged(t *testing.T) {
	store := &remoteStore{rules: []domain.Rule{{ID: "r1", UserID: "u2"}}}
	engine := &remoteEngine{}
	woken := 0
	remote := NewRemote(store, engine, func() { woken++ })
	ctx := context.Background()
	if err := remote.Changed(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if err := remote.Changed(ctx, "r2"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"create r1", "delete r2"}; !slices.Equal(engine.changes, want) {
		t.Fatalf("changes %v, want %v", engine.changes, want)
	}
	if woken != 2 {
		t.Fatalf("onChange ran %d times, want 2", woken)
	}

	store.fail = errors.New("down")
	if err := remote.Changed(ctx, "r1"); !errors.Is(err, store.fail) {
		t.Fatalf("err = %v, want the store error", err)
	}
	if len(engine.changes) != 2 || woken != 2 {
		t.Fatal("a failed lookup changed the engine or ran onChange")
	}
}

func TestRemoteResync(t *testing.T) {
	store := &remoteStore{rules: []domain.Rule{{ID: "r1"}, {ID: "r2"}}}
	engine := &remoteEngine{}
	woken := 0
	remote := NewRemote(store, engine, func() { woken++ })
	if err := remote.Resync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(engine.synced, []string{"r1", "r2"}) || woken != 1 {
		t.Fatalf("synced %v, onChange %d; want r1 r2 and 1", engine.synced, woken)
	}
	store.fail = errors.New("down")
	if err := remote.Resync(context.Background()); !errors.Is(err, store.fail) || woken != 1 {
		t.Fatalf("err = %v, onChange %d; want the store error and no wake", err, woken)
	}
}
