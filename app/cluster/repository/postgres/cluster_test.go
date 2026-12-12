package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"td-alerts/app/cluster/domain"
	clusterpg "td-alerts/app/cluster/repository/postgres"
	"td-alerts/app/cluster/service"
	"td-alerts/app/platform/postgres/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// instance is one cluster service on the shared database with a consumer that records its
// changes and acknowledges them when ack is on.
type instance struct {
	*service.Service
	mu      sync.Mutex
	gained  []string
	lost    []string
	pending []service.Change
	ack     bool
}

func newInstance(t *testing.T, db *sql.DB, id string, ttl time.Duration, symbols []string) *instance {
	t.Helper()
	cfg := service.Config{Heartbeat: ttl / 5, LeaseTTL: ttl, AdvertiseURL: "http://" + id, Replicas: 2, Resync: time.Hour}
	in := &instance{Service: service.New(cfg, id, clusterpg.NewStore(db)), ack: true}
	in.SetWanted("test", symbols)
	changes := in.Changes()
	go func() {
		for c := range changes {
			in.mu.Lock()
			in.gained = append(in.gained, c.Gained...)
			in.lost = append(in.lost, c.Lost...)
			if in.ack {
				c.Done()
			} else {
				in.pending = append(in.pending, c)
			}
			in.mu.Unlock()
		}
	}()
	t.Cleanup(func() { _ = in.Leave(context.Background()) })
	return in
}

// settle waits until the consumer has seen the changes sent so far.
func (in *instance) settle(t *testing.T, gained, lost int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		in.mu.Lock()
		g, l := len(in.gained), len(in.lost)
		in.mu.Unlock()
		if g >= gained && l >= lost {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: saw %d gained, %d lost; want %d, %d", in.ID(), g, l, gained, lost)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func step(t *testing.T, ins ...*instance) {
	t.Helper()
	for _, in := range ins {
		if err := in.Step(t.Context()); err != nil {
			t.Fatalf("%s: step: %v", in.ID(), err)
		}
	}
}

func symbolsN(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("S%03d", i)
	}
	return out
}

// leases returns the holder of every lease row.
func leases(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT symbol, owner FROM symbol_leases`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var s, o string
		if err := rows.Scan(&s, &o); err != nil {
			t.Fatal(err)
		}
		out[s] = o
	}
	return out
}

func fence(t *testing.T, db *sql.DB, me string, symbols ...string) []string {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	notOwned, err := clusterpg.FenceFor(me)(t.Context(), tx, symbols)
	if err != nil {
		t.Fatalf("fence: %v", err)
	}
	return notOwned
}

// converge steps both instances until neither changes its owned set.
func converge(t *testing.T, a, b *instance) {
	t.Helper()
	for range 10 {
		before := fmt.Sprint(a.Owned(), b.Owned())
		step(t, a, b)
		time.Sleep(20 * time.Millisecond) // the consumers acknowledge
		step(t, a, b)
		if fmt.Sprint(a.Owned(), b.Owned()) == before {
			return
		}
	}
	t.Fatal("ownership did not converge")
}

func TestTwoInstancesSplitTheSymbols(t *testing.T) {
	db, _, _ := pgtest.Open(t)
	symbols := append(symbolsN(40), "EVAL:A", "EVAL:B")
	a := newInstance(t, db, "a", 10*time.Second, symbols)
	b := newInstance(t, db, "b", 10*time.Second, symbols)
	converge(t, a, b)

	keys := append(symbolsN(40), domain.EvalShard)
	ao, bo := a.Owned(), b.Owned()
	if len(ao) == 0 || len(bo) == 0 {
		t.Fatalf("one instance owns nothing: a %d, b %d", len(ao), len(bo))
	}
	held := leases(t, db)
	for _, k := range keys {
		inA, inB := slices.Contains(ao, k), slices.Contains(bo, k)
		if inA == inB {
			t.Errorf("%s: owned by a %v, by b %v; want exactly one", k, inA, inB)
		}
		owner, _ := domain.Owner([]string{"a", "b"}, k)
		if held[k] != owner || (owner == "a") != inA {
			t.Errorf("%s: lease %q, a owns %v; want the hash owner %s", k, held[k], inA, owner)
		}
	}
	if len(held) != len(keys) {
		t.Errorf("%d lease rows, want %d", len(held), len(keys))
	}
	if a.Owns("EVAL:A") != a.Owns("EVAL") || a.Owns("EVAL:B") != a.Owns("EVAL:Z") || a.Owns("EVAL") == b.Owns("EVAL") {
		t.Error("EVAL and EVAL: symbols do not share one owner")
	}

	// OwnerURL names the lease holder, for EVAL and EVAL:x alike.
	owner, other := a, b
	if !a.Owns("EVAL") {
		owner, other = b, a
	}
	for _, sym := range []string{"EVAL", "EVAL:X"} {
		url, self, err := other.OwnerURL(sym)
		if err != nil || self || url != "http://"+owner.ID() {
			t.Errorf("non-owner OwnerURL(%s) = %q, %v, %v; want http://%s", sym, url, self, err, owner.ID())
		}
		url, self, err = owner.OwnerURL(sym)
		if err != nil || !self || url != "http://"+owner.ID() {
			t.Errorf("owner OwnerURL(%s) = %q, %v, %v; want self", sym, url, self, err)
		}
	}
	if _, _, err := a.OwnerURL("NOPE"); !errors.Is(err, domain.ErrNoOwner) {
		t.Errorf("OwnerURL of an unheld symbol: %v, want ErrNoOwner", err)
	}
}

func TestDeadInstanceLosesItsSymbolsAfterTheTTLNeverBefore(t *testing.T) {
	db, _, _ := pgtest.Open(t)
	const ttl = time.Second
	symbols := symbolsN(20)
	a := newInstance(t, db, "a", ttl, symbols)
	b := newInstance(t, db, "b", ttl, symbols)
	converge(t, a, b)
	aKeys := a.Owned()
	if len(aKeys) == 0 {
		t.Fatal("a owns nothing")
	}
	// a stops heartbeating, as after kill -9: its rows stay.
	step(t, a)
	var expires int64
	if err := db.QueryRow(`SELECT min(expires_at) FROM symbol_leases WHERE owner = 'a'`).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(ttl + 3*time.Second)
	for {
		step(t, b)
		var now int64
		if err := db.QueryRow(`SELECT (extract(epoch from clock_timestamp()) * 1e9)::bigint`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		owned := b.Owned()
		taken := 0
		for _, k := range aKeys {
			if slices.Contains(owned, k) {
				taken++
			}
		}
		if now < expires && taken > 0 {
			t.Fatalf("b took %d of a's symbols before a's leases expired", taken)
		}
		if taken == len(aKeys) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("b took %d of a's %d symbols within TTL + 3 s", taken, len(aKeys))
		}
		time.Sleep(ttl / 10)
	}
	if got := len(b.Owned()); got != len(symbols)+1 {
		t.Errorf("b owns %d keys, want all %d", got, len(symbols)+1)
	}
	b.settle(t, len(symbols)+1, 0)

	// a's fence now fails for every symbol it held; b's passes.
	sym := aKeys[0]
	if got := fence(t, db, "a", sym, "EVAL:Q"); !slices.Contains(got, sym) {
		t.Errorf("a's fence after the takeover = %v, want %s in it", got, sym)
	}
	if got := fence(t, db, "b", sym, "EVAL:Q"); len(got) != 0 {
		t.Errorf("b's fence = %v, want none", got)
	}
}

func TestFenceFailsOnceTheLeaseIsGone(t *testing.T) {
	db, _, _ := pgtest.Open(t)
	const ttl = 500 * time.Millisecond
	a := newInstance(t, db, "a", ttl, []string{"AAPL", "EVAL:X"})
	step(t, a)
	if got := fence(t, db, "a", "AAPL", "EVAL:X", "EVAL:Y", "AAPL"); len(got) != 0 {
		t.Fatalf("fence while held = %v, want none", got)
	}
	if got := fence(t, db, "a", "MSFT", "AAPL", "MSFT"); !slices.Equal(got, []string{"MSFT"}) {
		t.Fatalf("fence of an unwanted symbol = %v, want [MSFT]", got)
	}
	// No renewal: the lease expires on the database clock though no one took it.
	time.Sleep(ttl + 100*time.Millisecond)
	if got := fence(t, db, "a", "AAPL", "EVAL:X"); !slices.Equal(got, []string{"AAPL", "EVAL:X"}) {
		t.Fatalf("fence after expiry = %v, want [AAPL EVAL:X]", got)
	}
	// The renewal of an expired lease fails: a loses it, then takes it again as the owner.
	step(t, a)
	a.settle(t, 4, 2)
	if !a.Owns("AAPL") || len(fence(t, db, "a", "AAPL")) != 0 {
		t.Error("a did not take its expired lease back")
	}
}

func TestFenceHoldsOffATakeover(t *testing.T) {
	db, _, _ := pgtest.Open(t)
	store := clusterpg.NewStore(db)
	ctx := t.Context()
	if _, err := store.Acquire(ctx, "a", 200*time.Millisecond, []string{"AAPL"}); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if got, err := clusterpg.Fence(ctx, tx, "a", []string{"AAPL"}); err != nil || len(got) != 0 {
		t.Fatalf("fence = %v, %v", got, err)
	}
	time.Sleep(300 * time.Millisecond)
	done := make(chan []string)
	go func() {
		got, _ := store.Acquire(context.Background(), "b", time.Second, []string{"AAPL"})
		done <- got
	}()
	select {
	case got := <-done:
		t.Fatalf("b took the lease during a's fenced commit: %v", got)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-done; !slices.Equal(got, []string{"AAPL"}) {
		t.Errorf("b after a's commit took %v, want [AAPL]", got)
	}
}

func TestRollingJoinMovesAboutHalfAndWaitsForTheFlush(t *testing.T) {
	db, _, _ := pgtest.Open(t)
	symbols := symbolsN(200)
	a := newInstance(t, db, "a", 10*time.Second, symbols)
	a.mu.Lock()
	a.ack = false // a's consumer holds its Lost until the test releases it
	a.mu.Unlock()
	step(t, a)
	before := a.Owned()
	if len(before) != 201 {
		t.Fatalf("a alone owns %d keys, want 201", len(before))
	}

	b := newInstance(t, db, "b", 10*time.Second, symbols)
	step(t, b) // b is live but every lease is a's
	if len(b.Owned()) != 0 {
		t.Fatalf("b took %v while a holds the leases", b.Owned())
	}
	step(t, a) // a gives up b's share: Lost, the lease kept until a's consumer is done
	moved := slices.DeleteFunc(slices.Clone(before), func(k string) bool { return slices.Contains(a.Owned(), k) })
	if len(moved) < 70 || len(moved) > 130 {
		t.Fatalf("%d of 201 keys moved, want about half", len(moved))
	}
	a.settle(t, 201, len(moved))
	if got := fence(t, db, "a", moved...); len(got) != 0 {
		t.Fatalf("a's fence during the flush = %v, want none: the lease stays until Done", got)
	}
	step(t, a, b)
	if len(b.Owned()) != 0 {
		t.Fatalf("b took %v before a's consumer was done", b.Owned())
	}

	a.mu.Lock()
	for _, c := range a.pending {
		c.Done()
	}
	a.ack = true
	a.mu.Unlock()
	step(t, a, b)
	if !slices.Equal(b.Owned(), slices.Sorted(slices.Values(moved))) {
		t.Errorf("b owns %d keys, want exactly the %d moved", len(b.Owned()), len(moved))
	}
	for _, k := range a.Owned() {
		if !slices.Contains(before, k) || slices.Contains(moved, k) {
			t.Errorf("a's key %s moved", k)
		}
	}
	if got := fence(t, db, "a", moved...); len(got) != len(moved) {
		t.Errorf("a's fence after the hand-over passes %d moved keys", len(moved)-len(got))
	}
}

func TestLeaveHandsOverAtOnce(t *testing.T) {
	db, _, _ := pgtest.Open(t)
	symbols := symbolsN(20)
	a := newInstance(t, db, "a", 10*time.Second, symbols)
	b := newInstance(t, db, "b", 10*time.Second, symbols)
	converge(t, a, b)
	if err := a.Leave(t.Context()); err != nil {
		t.Fatal(err)
	}
	step(t, b)
	if len(b.Owned()) != 21 {
		t.Errorf("b owns %d keys right after a left, want 21", len(b.Owned()))
	}
}

func TestRefreshWantedReadsEveryRule(t *testing.T) {
	db, _, _ := pgtest.Open(t)
	if _, err := db.Exec(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES
		('r1', 'u1', 'n', '["AAPL","EVAL:X"]', '{}', 'stream', 1),
		('r2', 'u2', 'n', '["AAPL","MSFT"]', '{}', 'daily', 2)`); err != nil {
		t.Fatal(err)
	}
	a := newInstance(t, db, "a", 10*time.Second, nil)
	step(t, a) // the first step reads the rules
	if got := a.Owned(); !slices.Equal(got, []string{"AAPL", "EVAL", "MSFT"}) {
		t.Errorf("owned %v, want [AAPL EVAL MSFT]", got)
	}
}
