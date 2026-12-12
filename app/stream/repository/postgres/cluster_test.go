package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	cluster "td-alerts/app/cluster/domain"
	clusterpg "td-alerts/app/cluster/repository/postgres"
	clustersvc "td-alerts/app/cluster/service"
	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/platform/apperr"
	"td-alerts/app/platform/postgres/pgtest"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	streampg "td-alerts/app/stream/repository/postgres"
	"td-alerts/app/stream/service"
)

var t0 = time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

// fakeOwnership is the cluster as the test decides it; the lease rows are set
// to match through setLease and releaseLeases.
type fakeOwnership struct {
	mu    sync.Mutex
	owned map[string]bool
	ch    chan clustersvc.Change
}

func (o *fakeOwnership) Owns(symbol string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.owned[cluster.Shard(symbol)]
}

func (o *fakeOwnership) Changes() <-chan clustersvc.Change { return o.ch }

func (o *fakeOwnership) set(owns bool, shards ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range shards {
		o.owned[s] = owns
	}
}

// setLease makes owner the holder of the shards' leases, as an acquire of a
// free or expired lease does; they do not expire during the test.
func setLease(t *testing.T, db *sql.DB, owner string, shards ...string) {
	t.Helper()
	for _, s := range shards {
		if _, err := db.Exec(`INSERT INTO symbol_leases (symbol, owner, expires_at) VALUES ($1, $2, 9223372036854775807)
			ON CONFLICT (symbol) DO UPDATE SET owner = excluded.owner, expires_at = excluded.expires_at`, s, owner); err != nil {
			t.Fatal(err)
		}
	}
}

// releaseLeases deletes owner's leases of the shards, as the cluster does
// once a voluntary Lost is done.
func releaseLeases(t *testing.T, db *sql.DB, owner string, shards ...string) {
	t.Helper()
	for _, s := range shards {
		if _, err := db.Exec(`DELETE FROM symbol_leases WHERE symbol = $1 AND owner = $2`, s, owner); err != nil {
			t.Fatal(err)
		}
	}
}

// node is one instance: an engine restored from the shared database, its
// durable stream with a fenced store, and Follow running.
type node struct {
	id      string
	db      *sql.DB
	own     *fakeOwnership
	stream  *service.Stream
	changed chan struct{}
	kill    func()
}

var (
	liveSymbols = []string{"AAA", "BBB", "CCC", "DDD"}
	evalSymbols = []string{"EVAL:X", "EVAL:Y"}
)

func clusterRules() []rules.Rule {
	cond := func(left, op, right string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"left":%s,"op":%q,"right":%s}`, left, op, right))
	}
	const price = `{"price":{}}`
	sma := func(p int) string {
		return fmt.Sprintf(`{"indicator":{"name":"sma","interval":"1min","time_period":%d}}`, p)
	}
	rule := func(id string, c json.RawMessage, symbols []string) rules.Rule {
		return rules.Rule{ID: id, UserID: "u1", Name: id, Symbols: symbols, Condition: c, Class: rules.ClassStream}
	}
	return []rules.Rule{
		rule("up", cond(price, "crosses_above", `{"value":100}`), liveSymbols),
		rule("high", cond(price, "gt", `{"value":100.5}`), liveSymbols),
		rule("low", cond(price, "lt", `{"value":99.5}`), liveSymbols),
		rule("over-sma", cond(price, "crosses_above", sma(3)), evalSymbols),
		rule("under-sma", cond(price, "lt", sma(5)), evalSymbols),
	}
}

func insertRules(t *testing.T, db *sql.DB, defs []rules.Rule) {
	t.Helper()
	for i, r := range defs {
		symbols, err := json.Marshal(r.Symbols)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			r.ID, r.UserID, r.Name, string(symbols), string(r.Condition), string(r.Class), int64(i)); err != nil {
			t.Fatal(err)
		}
	}
}

func parser(t *testing.T) *condition.Parser {
	t.Helper()
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return condition.NewParser(cat)
}

// restored builds an engine from the database as a start does; own nil is a
// single instance that owns everything.
func restored(t *testing.T, store *streampg.Store, id string, own service.Ownership) *service.Engine {
	t.Helper()
	snap, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	var opts []service.Option
	if own != nil {
		opts = append(opts, service.WithOwnership(own))
	}
	e := service.New(service.DefaultConfig(), parser(t), service.Deps{NewID: func() string { n++; return fmt.Sprintf("%s-%d", id, n) }}, opts...)
	if skipped := e.Restore(snap); len(skipped) != 0 {
		t.Fatal(skipped)
	}
	return e
}

func startNode(t *testing.T, db *sql.DB, id string) *node {
	t.Helper()
	own := &fakeOwnership{owned: map[string]bool{}, ch: make(chan clustersvc.Change)}
	n := startWith(t, db, id, own)
	n.own = own
	return n
}

// startWith starts a node that follows own.
func startWith(t *testing.T, db *sql.DB, id string, own service.Ownership) *node {
	t.Helper()
	store := streampg.NewStore(db, streampg.WithFence(clusterpg.FenceFor(id)))
	s := service.NewStream(service.DefaultConfig(), restored(t, store, id, own), store, func(err error) { t.Errorf("%s: fatal: %v", id, err) })
	n := &node{id: id, db: db, stream: s, changed: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Follow(ctx, store, n.signal, nil) }()
	var once sync.Once
	n.kill = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("%s: follow: %v", id, err)
			}
		})
	}
	t.Cleanup(n.kill)
	return n
}

func (n *node) change(t *testing.T, c clustersvc.Change) {
	t.Helper()
	n.own.ch <- c
	n.handled(t)
}

// signal records that Follow handled a change; it never blocks Follow.
func (n *node) signal() {
	select {
	case n.changed <- struct{}{}:
	default:
	}
}

// handled waits until Follow has handled a change.
func (n *node) handled(t *testing.T) {
	t.Helper()
	select {
	case <-n.changed:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: change not handled", n.id)
	}
}

// gain acquires the shards' leases (free or expired) and reports Gained.
func (n *node) gain(t *testing.T, shards ...string) {
	t.Helper()
	setLease(t, n.db, n.id, shards...)
	n.own.set(true, shards...)
	n.change(t, clustersvc.Change{Gained: shards})
}

// release gives the shards up voluntarily: Lost is handled, then the leases go.
func (n *node) release(t *testing.T, shards ...string) {
	t.Helper()
	n.own.set(false, shards...)
	n.change(t, clustersvc.Change{Lost: shards})
	releaseLeases(t, n.db, n.id, shards...)
}

// event is one live tick or one batch of eval ticks.
type event struct {
	live *domain.Tick
	eval []domain.Tick
}

func events(seed uint64, n int, from time.Time) []event {
	rnd := rand.New(rand.NewPCG(seed, 7))
	px := map[string]float64{}
	ts := from
	next := func(sym string) domain.Tick {
		ts = ts.Add(time.Duration(1+rnd.IntN(12)) * time.Second)
		if _, ok := px[sym]; !ok {
			px[sym] = 100
		}
		px[sym] = math.Round((px[sym]+rnd.NormFloat64()*0.4)*100) / 100
		return domain.Tick{Symbol: sym, Price: px[sym], TS: ts, ReceivedAt: ts.Add(time.Second)}
	}
	var out []event
	for range n {
		if rnd.IntN(4) == 0 {
			var batch []domain.Tick
			for range 1 + rnd.IntN(3) {
				batch = append(batch, next(evalSymbols[rnd.IntN(len(evalSymbols))]))
			}
			out = append(out, event{eval: batch})
			continue
		}
		tick := next(liveSymbols[rnd.IntN(len(liveSymbols))])
		out = append(out, event{live: &tick})
	}
	return out
}

// reference runs the events through one instance without ownership on its own
// database and returns that database.
func reference(t *testing.T, defs []rules.Rule, evs []event) *sql.DB {
	t.Helper()
	db, _, _ := pgtest.Open(t)
	insertRules(t, db, defs)
	store := streampg.NewStore(db)
	s := service.NewStream(service.DefaultConfig(), restored(t, store, "ref", nil), store, func(err error) { t.Errorf("ref: fatal: %v", err) })
	for _, ev := range evs {
		deliver(t, []*service.Stream{s}, ev)
	}
	if err := s.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db
}

// deliver gives a live tick to every stream, as each instance's feed would
// get it if subscribed, and eval ticks to the first stream that accepts them.
// It returns the number of eval batches refused with 503 before one was taken.
func deliver(t *testing.T, streams []*service.Stream, ev event) (refused int) {
	t.Helper()
	ctx := context.Background()
	if ev.live != nil {
		for _, s := range streams {
			if err := s.OnTick(ctx, *ev.live); err != nil {
				t.Fatal(err)
			}
		}
		return 0
	}
	for _, s := range streams {
		_, err := s.Ingest(ctx, ev.eval)
		if err == nil {
			return refused
		}
		if !errors.Is(err, apperr.Unavailable) {
			t.Fatal(err)
		}
		refused++
	}
	t.Fatalf("no instance took the eval ticks %v", ev.eval)
	return refused
}

func run(t *testing.T, streams []*service.Stream, evs []event) (refused int) {
	t.Helper()
	for i, ev := range evs {
		refused += deliver(t, streams, ev)
		// Off the round numbers, so hand-offs find pending ticks to flush.
		if i%10 == 5 {
			for _, s := range streams {
				if err := s.Flush(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	return refused
}

func flushAll(t *testing.T, streams ...*service.Stream) {
	t.Helper()
	for _, s := range streams {
		if err := s.Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// rows reads a query's rows as sorted lines.
func rows(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rs, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	cols, err := rs.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rs.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(vals...))
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// alertLines are the stored alerts without ids and detection times.
func alertLines(t *testing.T, db *sql.DB) []string {
	t.Helper()
	return rows(t, db, `SELECT rule_id || '@' || symbol, ' ', triggered_at, ' ', "values" FROM alerts`)
}

const (
	barsQuery   = `SELECT symbol, ' ', "interval", ' ', start, ' ', open, ' ', high, ' ', low, ' ', close FROM bars`
	ticksQuery  = `SELECT symbol, ' ', last_tick_ts, ' ', last_price FROM symbol_state`
	statesQuery = `SELECT rule_id, ' ', symbol, ' ', active, ' ', coalesce(held, '-') FROM rule_state`
)

func sameRows(t *testing.T, what string, got, want []string) {
	t.Helper()
	if slices.Equal(got, want) {
		return
	}
	for i := range max(len(got), len(want)) {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			t.Fatalf("%s differ from one instance's (%d vs %d rows); first at %d:\n got  %s\n want %s", what, len(got), len(want), i, g, w)
		}
	}
}

func checkAlerts(t *testing.T, got, want *sql.DB) {
	t.Helper()
	g, w := alertLines(t, got), alertLines(t, want)
	if len(w) < 20 {
		t.Fatalf("only %d alerts: the test checks too little", len(w))
	}
	sameRows(t, "alerts", g, w)
}

// TestTwoInstancesProduceEveryAlertOnce: two instances on one database split
// the symbols and both get every live tick; eval ticks go to the instance
// that owns EVAL (the other answers 503). The alerts equal one instance's.
func TestTwoInstancesProduceEveryAlertOnce(t *testing.T) {
	defs := clusterRules()
	evs := events(1, 600, t0)
	want := reference(t, defs, evs)

	db, _, _ := pgtest.Open(t)
	insertRules(t, db, defs)
	a, b := startNode(t, db, "a"), startNode(t, db, "b")
	a.gain(t, "AAA", "BBB", cluster.EvalShard)
	b.gain(t, "CCC", "DDD")

	refused := run(t, []*service.Stream{b.stream, a.stream}, evs)
	flushAll(t, a.stream, b.stream)
	if refused == 0 {
		t.Fatal("the instance without EVAL never refused eval ticks")
	}
	checkAlerts(t, db, want)
	sameRows(t, "rule states", rows(t, db, statesQuery), rows(t, want, statesQuery))
	sameRows(t, "bars", rows(t, db, barsQuery), rows(t, want, barsQuery))
	sameRows(t, "last ticks", rows(t, db, ticksQuery), rows(t, want, ticksQuery))
}

// TestKilledInstanceShardsMoveWithoutLossOrDuplicate: instance a dies without
// a flush; after its leases expire b takes its shards over and restores them.
// a goes on as a zombie, getting every tick: each of its commits is fenced, so
// it adds no alert, and it neither stops nor fails. The alerts equal one
// instance's that never stopped.
func TestKilledInstanceShardsMoveWithoutLossOrDuplicate(t *testing.T) {
	defs := clusterRules()
	evs := events(2, 900, t0)
	want := reference(t, defs, evs)

	db, _, _ := pgtest.Open(t)
	insertRules(t, db, defs)
	a, b := startNode(t, db, "a"), startNode(t, db, "b")
	a.gain(t, "AAA", "BBB", cluster.EvalShard)
	b.gain(t, "CCC", "DDD")
	half := len(evs) / 2
	run(t, []*service.Stream{a.stream, b.stream}, evs[:half])

	a.kill() // no flush: its pending last ticks are lost, as with kill -9
	b.gain(t, "AAA", "BBB", cluster.EvalShard)

	// The zombie gets every tick first; its eval ticks are refused with 503.
	refused := run(t, []*service.Stream{a.stream, b.stream}, evs[half:])
	flushAll(t, a.stream, b.stream)
	checkAlerts(t, db, want)
	if refused == 0 {
		t.Fatal("the zombie never refused eval ticks")
	}
}

// TestVoluntaryMoveKeepsAlertsAndOpenCandle hands every shard from one
// instance to the other in the middle of minutes, in the voluntary order (stop,
// flush under the lease, drop, release; then the other acquires and restores),
// several times and once more after the last tick. No alert is lost or
// repeated, and the stored candles (the open ones included), last ticks and
// rule states equal one instance's.
func TestVoluntaryMoveKeepsAlertsAndOpenCandle(t *testing.T) {
	defs := clusterRules()
	evs := events(3, 900, t0.Add(20*time.Second))
	want := reference(t, defs, evs)

	db, _, _ := pgtest.Open(t)
	insertRules(t, db, defs)
	a, b := startNode(t, db, "a"), startNode(t, db, "b")
	all := append([]string{cluster.EvalShard}, liveSymbols...)
	a.gain(t, all...)
	from, to, done := a, b, 0
	for _, cut := range []int{150, 400, 401, 700, len(evs)} {
		// No flush here: the hand-off flushes what is pending.
		run(t, []*service.Stream{a.stream, b.stream}, evs[done:cut])
		done = cut
		from.release(t, all...)
		setLease(t, db, to.id, all...)
		to.own.set(true, all...)
		// Until Gained is handled the new owner refuses eval ticks: applied to
		// an empty state they would overwrite the stored open candles.
		probe := []domain.Tick{{Symbol: evalSymbols[0], Price: 1, TS: t0.Add(24 * time.Hour)}}
		if _, err := to.stream.Ingest(context.Background(), probe); !errors.Is(err, apperr.Unavailable) {
			t.Fatalf("eval ticks before the gained shard was restored: %v, want apperr.Unavailable", err)
		}
		to.change(t, clustersvc.Change{Gained: all})
		from, to = to, from
	}
	flushAll(t, a.stream, b.stream)
	checkAlerts(t, db, want)
	sameRows(t, "bars", rows(t, db, barsQuery), rows(t, want, barsQuery))
	sameRows(t, "last ticks", rows(t, db, ticksQuery), rows(t, want, ticksQuery))
	sameRows(t, "rule states", rows(t, db, statesQuery), rows(t, want, statesQuery))
}

// TestRollingJoinWithTheClusterService runs the real cluster service: a owns
// every shard, b joins mid-stream and the rendezvous hash moves some shards to
// it. a handles the voluntary Lost (flush under the lease, drop) and calls
// Done; only then does the cluster delete a's leases and b acquire and restore
// them. The stored alerts, candles, last ticks and rule states equal one
// instance's.
func TestRollingJoinWithTheClusterService(t *testing.T) {
	defs := clusterRules()
	evs := events(4, 900, t0.Add(20*time.Second))
	want := reference(t, defs, evs)

	db, _, _ := pgtest.Open(t)
	insertRules(t, db, defs)
	cfg := clustersvc.Config{Heartbeat: 2 * time.Second, LeaseTTL: time.Minute, AdvertiseURL: "http://x", Replicas: 2, Resync: time.Hour}
	// Leave is registered after the node, so it runs first: the node's Follow
	// acknowledges the Lost and Leave need not wait for half the TTL.
	member := func(id string) (*clustersvc.Service, *node) {
		c := clustersvc.New(cfg, id, clusterpg.NewStore(db))
		n := startWith(t, db, id, c)
		t.Cleanup(func() { _ = c.Leave(context.Background()) })
		return c, n
	}
	step := func(c *clustersvc.Service) {
		t.Helper()
		if err := c.Step(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ca, a := member("td-alerts-0")
	step(ca)
	a.handled(t)
	if got := len(ca.Owned()); got != 5 {
		t.Fatalf("a owns %d shards alone, want 5", got)
	}
	half := len(evs) / 2
	run(t, []*service.Stream{a.stream}, evs[:half])

	cb, b := member("td-alerts-1")
	step(cb) // b is live; a still holds every lease
	step(ca) // a gives b's share up: Lost, the leases kept until a is done
	if len(ca.Owned()) == 5 {
		t.Fatal("no shard moved to b: the test checks nothing")
	}
	a.handled(t)
	step(ca) // Done: a's acknowledged releases are deleted
	step(cb) // b acquires them: Gained
	b.handled(t)
	if len(cb.Owned())+len(ca.Owned()) != 5 {
		t.Fatalf("a owns %v, b owns %v", ca.Owned(), cb.Owned())
	}
	run(t, []*service.Stream{a.stream, b.stream}, evs[half:])
	flushAll(t, a.stream, b.stream)
	checkAlerts(t, db, want)
	sameRows(t, "bars", rows(t, db, barsQuery), rows(t, want, barsQuery))
	sameRows(t, "last ticks", rows(t, db, ticksQuery), rows(t, want, ticksQuery))
	sameRows(t, "rule states", rows(t, db, statesQuery), rows(t, want, statesQuery))
}

// TestCommitWithFenceLeavesOutShardsNotOwned: the shards the fence reports are
// left out entirely, the rest is committed, and ErrFenced names them.
func TestCommitWithFenceLeavesOutShardsNotOwned(t *testing.T) {
	ctx := context.Background()
	db, _, _ := pgtest.Open(t)
	insertRules(t, db, []rules.Rule{{ID: "r", UserID: "u1", Symbols: []string{"AAA", "BBB", "EVAL:X"}, Condition: json.RawMessage(`{}`), Class: rules.ClassStream}})
	setLease(t, db, "me", "AAA")
	setLease(t, db, "other", cluster.EvalShard)
	store := streampg.NewStore(db, streampg.WithFence(clusterpg.FenceFor("me")))
	ts := t0
	step := domain.Step{Evict: []string{"EVAL:Y"}, Forget: []string{"BBB"}}
	for _, sym := range []string{"AAA", "BBB", "EVAL:X"} {
		step.Alerts = append(step.Alerts, alerts.Alert{ID: "a-" + sym, UserID: "u1", RuleID: "r", Symbol: sym, TriggeredAt: ts, DetectedAt: ts})
		step.RuleStates = append(step.RuleStates, rules.RuleState{RuleID: "r", Symbol: sym, Active: true})
		step.Symbols = append(step.Symbols, domain.SymbolState{Symbol: sym, LastTick: ts, LastPrice: 1})
		step.Bars = append(step.Bars, domain.Candle{Symbol: sym, Interval: "1min", Bar: indicator.Bar{Start: ts, Close: 1}})
	}
	// Rows of the shards not owned, which the step must not touch.
	if _, err := db.Exec(`INSERT INTO symbol_state VALUES ('EVAL:Y', 0, 7), ('BBB', 0, 7)`); err != nil {
		t.Fatal(err)
	}
	err := store.Commit(ctx, step)
	f, ok := errors.AsType[cluster.ErrFenced](err)
	if !ok {
		t.Fatalf("commit: %v, want ErrFenced", err)
	}
	slices.Sort(f.Symbols)
	if !slices.Equal(f.Symbols, []string{"BBB", cluster.EvalShard}) {
		t.Fatalf("fenced %v, want BBB and EVAL", f.Symbols)
	}
	for _, q := range []string{`SELECT symbol FROM alerts`, `SELECT symbol FROM rule_state`, `SELECT symbol FROM bars`} {
		if got := rows(t, db, q); !slices.Equal(got, []string{"AAA"}) {
			t.Errorf("%s: %v, want only AAA", q, got)
		}
	}
	if got := strings.Join(rows(t, db, `SELECT symbol, last_price FROM symbol_state`), ","); got != "AAA1,BBB7,EVAL:Y7" {
		t.Errorf("last ticks %s: those of the fenced shards must stay", got)
	}

	// Without a fence (one instance) everything is written.
	if err := streampg.NewStore(db).Commit(ctx, domain.Step{Forget: []string{"BBB"}}); err != nil {
		t.Fatal(err)
	}
}
