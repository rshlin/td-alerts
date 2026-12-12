package service_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/app/cluster/domain"
	"td-alerts/app/cluster/service"
)

// fakeStore is a one-instance lease table whose calls can fail.
type fakeStore struct {
	live     []string
	held     map[string]bool
	released []string
	fail     error
}

func (f *fakeStore) Heartbeat(context.Context, string, string, time.Duration) ([]string, error) {
	return f.live, f.fail
}

func (f *fakeStore) Renew(_ context.Context, _ string, _ time.Duration, keys []string) ([]string, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	var out []string
	for _, k := range keys {
		if f.held[k] {
			out = append(out, k)
		}
	}
	return out, nil
}

func (f *fakeStore) Acquire(_ context.Context, _ string, _ time.Duration, keys []string) ([]string, error) {
	for _, k := range keys {
		f.held[k] = true
	}
	return keys, f.fail
}

func (f *fakeStore) Release(_ context.Context, _ string, keys []string) error {
	for _, k := range keys {
		delete(f.held, k)
	}
	f.released = append(f.released, keys...)
	return f.fail
}

func (f *fakeStore) Leave(context.Context, string) error { return nil }

func (f *fakeStore) Holder(context.Context, string) (string, string, error) {
	return "", "", domain.ErrNoOwner
}

func (f *fakeStore) RuleSymbols(context.Context) ([]string, error) { return nil, nil }

func receive(t *testing.T, ch <-chan service.Change) service.Change {
	t.Helper()
	select {
	case c := <-ch:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no change")
		return service.Change{}
	}
}

func TestLeasesAreGivenUpAfterATTLWithoutRenewal(t *testing.T) {
	now := time.Unix(1000, 0)
	store := &fakeStore{live: []string{"a"}, held: map[string]bool{}}
	s := service.New(service.DefaultConfig(), "a", store, service.WithClock(func() time.Time { return now }))
	changes := s.Changes()
	s.SetWanted("eval", []string{"AAPL"})
	if err := s.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if c := receive(t, changes); !slices.Equal(c.Gained, []string{"AAPL", "EVAL"}) {
		t.Fatalf("gained %v", c.Gained)
	}
	// The database is unreachable: the leases are kept for one TTL after the last renewal.
	store.fail = errors.New("connection refused")
	now = now.Add(10 * time.Second)
	if err := s.Step(t.Context()); err == nil || !s.Owns("AAPL") {
		t.Fatalf("step at TTL: %v, owns %v; want an error and still owned", err, s.Owns("AAPL"))
	}
	now = now.Add(time.Millisecond)
	if err := s.Step(t.Context()); err == nil {
		t.Fatal("step without database succeeded")
	}
	if s.Owns("AAPL") || s.Owns("EVAL:X") {
		t.Fatal("still owned after a TTL without renewal")
	}
	if c := receive(t, changes); !slices.Equal(c.Lost, []string{"AAPL", "EVAL"}) {
		t.Fatalf("lost %v", c.Lost)
	}
}

func TestVoluntaryReleaseWaitsForEverySubscriber(t *testing.T) {
	store := &fakeStore{live: []string{"a"}, held: map[string]bool{}}
	s := service.New(service.DefaultConfig(), "a", store)
	one, two := s.Changes(), s.Changes()
	s.SetWanted("eval", []string{"AAPL"})
	if err := s.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	receive(t, one).Done()
	receive(t, two).Done()
	s.SetWanted("eval", nil) // AAPL is no longer wanted
	if err := s.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	c1, c2 := receive(t, one), receive(t, two)
	if !slices.Equal(c1.Lost, []string{"AAPL"}) || s.Owns("AAPL") {
		t.Fatalf("lost %v, owns %v", c1.Lost, s.Owns("AAPL"))
	}
	c1.Done()
	c1.Done() // a repeated Done counts once
	if err := s.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(store.released) != 0 {
		t.Fatalf("released %v before the second subscriber was done", store.released)
	}
	c2.Done()
	if err := s.Step(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.released, []string{"AAPL"}) {
		t.Fatalf("released %v, want [AAPL]", store.released)
	}
	// Leave sends Lost of what is left, waits for Done, then closes the subscriptions.
	closed := make(chan struct{}, 2)
	for _, ch := range []<-chan service.Change{one, two} {
		go func() {
			for c := range ch {
				c.Done()
			}
			closed <- struct{}{}
		}()
	}
	if err := s.Leave(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(store.released, "EVAL") {
		t.Errorf("Leave released %v, want EVAL among them", store.released)
	}
	<-closed
	<-closed
}

func TestSoloOwnsEverything(t *testing.T) {
	var o service.Ownership = service.Solo{}
	o.SetWanted("rules", []string{"AAPL"})
	if !o.Owns("AAPL") || !o.Owns("EVAL") || !o.Owns("EVAL:X") {
		t.Error("Solo does not own a symbol")
	}
	if url, self, err := o.OwnerURL("EVAL"); url != "" || !self || err != nil {
		t.Errorf("OwnerURL = %q, %v, %v; want self", url, self, err)
	}
	select {
	case c := <-o.Changes():
		t.Errorf("Solo sent a change: %v", c)
	default:
	}
}

func TestConfig(t *testing.T) {
	if err := service.DefaultConfig().Validate(); err != nil {
		t.Errorf("defaults: %v", err)
	}
	bad := service.Config{Heartbeat: time.Second, LeaseTTL: time.Second, Replicas: 2}
	err := bad.Validate()
	for _, want := range []string{"CLUSTER_LEASE_TTL", "CLUSTER_ADVERTISE_URL", "CLUSTER_RESYNC"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Validate() = %v, want it to name %s", err, want)
		}
	}
}
