package service_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	cluster "td-alerts/app/cluster/domain"
	clustersvc "td-alerts/app/cluster/service"
	"td-alerts/app/platform/apperr"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// fakeOwnership is the cluster as the tests decide it.
type fakeOwnership struct {
	mu    sync.Mutex
	owned map[string]bool
	ch    chan clustersvc.Change
}

func newOwnership() *fakeOwnership {
	return &fakeOwnership{owned: map[string]bool{}, ch: make(chan clustersvc.Change, 8)}
}

func (o *fakeOwnership) Owns(symbol string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.owned[cluster.Shard(symbol)]
}

func (o *fakeOwnership) Changes() <-chan clustersvc.Change { return o.ch }

func (o *fakeOwnership) set(shard string, owns bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.owned[shard] = owns
}

// gain owns the shards and restores them empty, as a first owner does.
func (o *fakeOwnership) gain(e *service.Engine, shards ...string) {
	for _, s := range shards {
		o.set(s, true)
		e.RestoreSymbol(s, service.Snapshot{})
	}
}

// fencingStore is a fakeStore that leaves out the shards in fenced, as the
// Postgres store WithFence does, and reports them.
type fencingStore struct {
	fakeStore
	fenced []string
}

func (f *fencingStore) Commit(ctx context.Context, step domain.Step) error {
	f.mu.Lock()
	fenced := slices.Clone(f.fenced)
	f.mu.Unlock()
	out := func(sym string) bool { return slices.Contains(fenced, cluster.Shard(sym)) }
	var hit []string
	for _, a := range step.Alerts {
		if out(a.Symbol) && !slices.Contains(hit, cluster.Shard(a.Symbol)) {
			hit = append(hit, cluster.Shard(a.Symbol))
		}
	}
	for _, st := range step.Symbols {
		if out(st.Symbol) && !slices.Contains(hit, cluster.Shard(st.Symbol)) {
			hit = append(hit, cluster.Shard(st.Symbol))
		}
	}
	step.Alerts = slices.DeleteFunc(step.Alerts, func(a alerts.Alert) bool { return out(a.Symbol) })
	step.Symbols = slices.DeleteFunc(step.Symbols, func(st domain.SymbolState) bool { return out(st.Symbol) })
	step.Bars = slices.DeleteFunc(step.Bars, func(c domain.Candle) bool { return out(c.Symbol) })
	step.RuleStates = slices.DeleteFunc(step.RuleStates, func(st rules.RuleState) bool { return out(st.Symbol) })
	if err := f.fakeStore.Commit(ctx, step); err != nil {
		return err
	}
	if len(hit) > 0 {
		return cluster.ErrFenced{Symbols: hit}
	}
	return nil
}

func (f *fencingStore) fence(shards ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fenced = shards
}

func allAlerts(steps []domain.Step) []string {
	var out []string
	for _, s := range steps {
		out = append(out, fired(s)...)
	}
	return out
}

func newOwnedStream(t *testing.T, store service.Store) (*service.Stream, *service.Engine, *fakeOwnership, *fatals) {
	t.Helper()
	own := newOwnership()
	e := service.New(service.DefaultConfig(), newParser(t), service.Deps{Now: func() time.Time { return detected }}, service.WithOwnership(own))
	f := &fatals{}
	return service.NewStream(service.DefaultConfig(), e, store, f.record), e, own, f
}

// TestOwnedShardsOnly: rules are compiled whatever the ownership, but pairs,
// subscriptions and ticks exist only for shards restored after they were gained.
func TestOwnedShardsOnly(t *testing.T) {
	store := &fakeStore{}
	s, e, own, f := newOwnedStream(t, store)
	ctx := context.Background()
	if skipped := e.Restore(service.Snapshot{Rules: []rules.Rule{
		streamRule("r1", cmp(price, "gt", val(100)), live, "ETH/USD", sym),
	}}); len(skipped) != 0 {
		t.Fatal(skipped)
	}
	if w := e.Wanted(); len(w) != 0 {
		t.Fatalf("wanted %v before any shard is gained", w)
	}
	own.gain(e, live)
	if w := e.Wanted(); len(w) != 1 || w[live] != 1 {
		t.Fatalf("wanted %v, want only %s", w, live)
	}
	for _, tick := range []domain.Tick{tk("ETH/USD", 0, 101), tk(live, 1, 101)} {
		if err := s.OnTick(ctx, tick); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Ingest(ctx, []domain.Tick{tk(sym, 2, 101)}); !errors.Is(err, apperr.Unavailable) {
		t.Fatalf("ingest of an EVAL shard not owned: %v, want apperr.Unavailable", err)
	}
	if got := allAlerts(store.committed()); !slices.Equal(got, []string{"r1@" + live}) {
		t.Fatalf("alerts %v, want only r1@%s", got, live)
	}

	// The cluster lost the shard; ticks stop before Lost is handled.
	own.set(live, false)
	if err := s.OnTick(ctx, tk(live, 3, 99)); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Merge(ctx, service.WarmPair{Symbol: live, Interval: "1min"}, nil, t0); err != nil || res != service.MergeStale {
		t.Fatalf("merge of a lost shard: %v %v, want stale", res, err)
	}
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	for _, st := range store.committed() {
		if len(st.RuleStates) > 0 && !st.RuleStates[len(st.RuleStates)-1].Active {
			t.Fatalf("a tick after the loss reached the engine: %+v", st)
		}
	}
	if f.count() != 0 {
		t.Fatal("fatal called")
	}
}

// TestSoloOwnsEverything: the single-instance ownership needs no Gained.
func TestSoloOwnsEverything(t *testing.T) {
	e := service.New(service.DefaultConfig(), newParser(t), service.Deps{}, service.WithOwnership(clustersvc.Solo{}))
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), live))
	if w := e.Wanted(); w[live] != 1 || !e.Accepts(sym) {
		t.Fatalf("wanted %v, accepts %s %v: Solo must own everything", w, sym, e.Accepts(sym))
	}
}

// TestFencedEvalIngestIs503 fences the EVAL shard during an /eval/ticks commit:
// Ingest returns apperr.Unavailable, the process keeps running, every EVAL:
// symbol is dropped, and other shards go on.
func TestFencedEvalIngestIs503(t *testing.T) {
	store := &fencingStore{}
	s, e, own, f := newOwnedStream(t, store)
	ctx := context.Background()
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), sym, "EVAL:B", live))
	own.gain(e, cluster.EvalShard, live)
	if _, err := s.Ingest(ctx, []domain.Tick{tk(sym, 0, 99), tk("EVAL:B", 0, 99)}); err != nil {
		t.Fatal(err)
	}

	store.fence(cluster.EvalShard)
	own.set(cluster.EvalShard, false) // the lease expired; the cluster sends Lost later
	_, err := s.Ingest(ctx, []domain.Tick{tk(sym, 1, 101)})
	if !errors.Is(err, apperr.Unavailable) {
		t.Fatalf("fenced ingest: %v, want apperr.Unavailable", err)
	}
	if f.count() != 0 {
		t.Fatal("a fenced commit called fatal")
	}
	for _, n := range []string{sym, "EVAL:B"} {
		if e.Accepts(n) {
			t.Errorf("%s still accepted after the EVAL shard was fenced", n)
		}
	}
	if got := allAlerts(store.committed()); len(got) != 0 {
		t.Fatalf("fenced alerts stored: %v", got)
	}

	// Other shards are untouched; EVAL comes back only by a new gain.
	if err := s.OnTick(ctx, tk(live, 2, 101)); err != nil {
		t.Fatal(err)
	}
	store.fence()
	own.set(cluster.EvalShard, true)
	e.RestoreSymbol(cluster.EvalShard, service.Snapshot{})
	if _, err := s.Ingest(ctx, []domain.Tick{tk(sym, 3, 101)}); err != nil {
		t.Fatal(err)
	}
	if got := allAlerts(store.committed()); !slices.Equal(got, []string{"r1@" + live, "r1@" + sym}) {
		t.Fatalf("alerts %v", got)
	}
}

// TestFencedLiveFlushDropsPendingOfThatShard: a flush fenced for one live shard
// writes the other shards' pending ticks and drops the fenced shard only.
func TestFencedLiveFlushDropsPendingOfThatShard(t *testing.T) {
	store := &fencingStore{}
	s, e, own, f := newOwnedStream(t, store)
	ctx := context.Background()
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), live, "ETH/USD"))
	own.gain(e, live, "ETH/USD")
	for _, tick := range []domain.Tick{tk(live, 0, 99), tk("ETH/USD", 0, 99)} {
		if err := s.OnTick(ctx, tick); err != nil {
			t.Fatal(err)
		}
	}
	store.fence("ETH/USD")
	if err := s.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if f.count() != 0 {
		t.Fatal("fatal called")
	}
	var syms []string
	for _, st := range store.committed() {
		syms = append(syms, symbolNames(st)...)
	}
	if !slices.Equal(syms, []string{live}) {
		t.Fatalf("stored last ticks of %v, want only %s", syms, live)
	}
	if e.Accepts("ETH/USD") || !e.Accepts(live) {
		t.Fatal("only the fenced shard must be dropped")
	}
	if w := e.Wanted(); len(w) != 1 || w[live] != 1 {
		t.Fatalf("wanted %v after the fence", w)
	}
}

// loaderFunc is a SymbolLoader.
type loaderFunc func(ctx context.Context, symbol string) (service.Snapshot, error)

func (f loaderFunc) LoadSymbol(ctx context.Context, symbol string) (service.Snapshot, error) {
	return f(ctx, symbol)
}

// TestFollowMovesShards: Gained restores the stored state through the loader;
// a voluntary Lost flushes the pending ticks while the lease is held, then drops
// the shard without writing anything of its own.
func TestFollowMovesShards(t *testing.T) {
	store := &fakeStore{}
	s, e, own, f := newOwnedStream(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	create(t, e, streamRule("r1", cmp(price, "gt", val(100)), live))
	loads := 0
	loader := loaderFunc(func(_ context.Context, symbol string) (service.Snapshot, error) {
		if loads++; loads == 1 {
			return service.Snapshot{}, errors.New("database restarting")
		}
		return service.Snapshot{
			States:  []rules.RuleState{{RuleID: "r1", Symbol: symbol, Active: true}},
			Symbols: []domain.SymbolState{{Symbol: symbol, LastTick: t0, LastPrice: 101}},
		}, nil
	})
	changed := make(chan struct{}, 4)
	done := make(chan error, 1)
	go func() { done <- s.Follow(ctx, loader, func() { changed <- struct{}{} }, nil) }()
	wait := func() {
		t.Helper()
		select {
		case <-changed:
		case <-time.After(5 * time.Second):
			t.Fatal("change not handled")
		}
	}

	own.set(live, true)
	own.ch <- clustersvc.Change{Gained: []string{live}}
	wait()
	if loads != 2 {
		t.Fatalf("%d loads, want a retry after the failed one", loads)
	}
	// The stored state says active: a price still above does not fire again.
	if err := s.OnTick(ctx, tk(live, 1, 102)); err != nil {
		t.Fatal(err)
	}
	if got := allAlerts(store.committed()); len(got) != 0 {
		t.Fatalf("alerts %v after restore of an active rule", got)
	}
	before := len(store.committed())

	own.set(live, false)
	own.ch <- clustersvc.Change{Lost: []string{live}}
	wait()
	steps := store.committed()[before:]
	if len(steps) != 1 || !slices.Equal(symbolNames(steps[0]), []string{live}) || steps[0].Symbols[0].LastPrice != 102 {
		t.Fatalf("lost shard: committed %+v, want the pending last tick flushed", steps)
	}
	if e.Accepts(live) || len(e.Wanted()) != 0 {
		t.Fatal("lost shard still in the engine")
	}
	if err := s.Flush(ctx); err != nil || len(store.committed()) != before+1 {
		t.Fatalf("drop wrote something: %v", err)
	}
	cancel()
	if err := <-done; err != nil || f.count() != 0 {
		t.Fatalf("follow: %v, fatals %d", err, f.count())
	}
}

// TestDropAndRestoreSymbolContinueLikeUninterrupted moves the EVAL shard out
// and back in through the store's state at random points: the alerts equal
// those of an engine that never moved it. (A live shard warms up after a move,
// as after a restart, so it is compared in the Postgres hand-off tests.)
func TestDropAndRestoreSymbolContinueLikeUninterrupted(t *testing.T) {
	for seed := range uint64(4) {
		rnd := rand.New(rand.NewPCG(seed, 41))
		g := gen{rnd}
		var defs []rules.Rule
		for i := range 6 {
			defs = append(defs, streamRule("r"+string(rune('0'+i)), g.condition(2), "EVAL:A", "EVAL:B", live))
		}
		ref := newEngine(t, service.DefaultConfig())
		own := newOwnership()
		moved := service.New(service.DefaultConfig(), newParser(t), service.Deps{Now: func() time.Time { return detected }}, service.WithOwnership(own))
		for _, r := range defs {
			create(t, ref, r)
		}
		moved.Restore(service.Snapshot{Rules: defs})
		own.gain(moved, cluster.EvalShard, live)
		for _, iv := range domain.Intervals() {
			ref.SetWarming(live, iv.Name, false)
			moved.SetWarming(live, iv.Name, false)
		}
		fold := newStoreFold()
		ts, px := t0, 100.0
		var want, got []string
		for i := range 600 {
			if i%97 == 50 {
				moved.DropSymbol("EVAL:B")
				moved.RestoreSymbol(cluster.EvalShard, fold.snapshot(nil))
			}
			ts = ts.Add(time.Duration(1+rnd.IntN(30)) * time.Second)
			px += rnd.NormFloat64() * 0.3
			symbol := []string{"EVAL:A", "EVAL:B", live}[rnd.IntN(3)]
			tick := domain.Tick{Symbol: symbol, Price: px, TS: ts, ReceivedAt: ts.Add(time.Second)}
			want = append(want, engineLines(apply(t, ref, tick))...)
			step := apply(t, moved, tick)
			fold.add(step)
			got = append(got, engineLines(step)...)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d: %s", seed, firstDiff(got, want))
		}
		if len(want) < 5 {
			t.Fatalf("seed %d: only %d alerts", seed, len(want))
		}
	}
}
