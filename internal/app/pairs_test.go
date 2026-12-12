package app

import (
	"cmp"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/transport/inproc"
	"td-alerts/internal/domain"
	"td-alerts/internal/flood"
	"td-alerts/internal/oracle"
)

// TestPairAcrossShardsMatchesSingleShard also asks the oracle. It floods over one connection, so that the order of
// the ticks of two symbols is defined.
func TestPairAcrossShardsMatchesSingleShard(t *testing.T) {
	cfg := flood.Config{
		Seed: 5, Symbols: 8, Ticks: 40_000, GapProb: 0.05, TSStep: 20 * time.Millisecond, Late: 0.05, Duplicate: 0.05,
	}
	symbols := flood.New(cfg).Symbols()
	rng := rand.New(rand.NewPCG(6, 0))
	specs := []domain.SeriesSpec{
		{},
		{Kind: domain.KindSMA, N: 5},
		{Kind: domain.KindEMA, N: 20},
		{Kind: domain.KindPctChange, Base: domain.BaseMin, Window: int64(30 * time.Second)},
	}
	rules := make([]*domain.Rule, 300)
	expected := make([]oracle.Rule, len(rules))
	apart := 0
	for i := range rules {
		a, b := &symbols[rng.IntN(len(symbols))], &symbols[rng.IntN(len(symbols))]
		r := &domain.Rule{
			ID: fmt.Sprintf("p%d", i), Owner: "u1", Symbol: a.Name, Series: specs[rng.IntN(3)],
			Mode: domain.Mode(i % 5), Rearm: domain.Rearm(i % 3), Cooldown: int64(i%3/2) * int64(5*time.Second),
			Pair: &domain.PairSpec{Op: domain.PairOp(i % 2), OtherSymbol: b.Name, Other: specs[rng.IntN(len(specs))]},
			// Where the prices of both symbols start.
			Level: a.Price(flood.Steps/2) - b.Price(flood.Steps/2),
		}
		if r.Pair.Op == domain.Ratio {
			r.Level = a.Price(flood.Steps/2) / b.Price(flood.Steps/2)
		}
		if r.Pair.Other.Kind == domain.KindPctChange {
			r.Level = a.Price(flood.Steps / 2)
		}
		if i%4 == 0 {
			r.All = []domain.Condition{{Series: specs[rng.IntN(3)], Above: i%8 == 0, Level: a.Price(flood.Steps / 2)}}
		}
		rules[i], expected[i] = r, oracle.Rule{Rule: *r, SeriesFromStart: true}
	}

	run := func(shards int) []oracle.Fire {
		settings := testSettings()
		settings.Shards, settings.BatchTicks = shards, 8
		settings.DropStale, settings.DropDuplicates = true, true
		log := firelog.New(firelog.Config{})
		e, shutdown := start(t, settings, log, rules...)
		conn, err := inproc.New(flood.New(cfg).Fill).Open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		ingest(t, e, conn)
		shutdown()
		if s := e.Stats(); s.Ticks != uint64(cfg.Ticks) || (s.ForeignTicks > 0) != (shards > 1) {
			t.Errorf("%d shards: %+v", shards, s)
		}
		apart = 0
		for _, r := range rules {
			if _, ok := subscriptionOf(r, &e.placement); ok {
				apart++
			}
		}
		got := fires(t, log)
		slices.SortFunc(got, func(a, b oracle.Fire) int {
			return cmp.Or(cmp.Compare(a.RuleID, b.RuleID), cmp.Compare(a.FireNo, b.FireNo))
		})
		return got
	}
	single, sharded := run(1), run(4)
	if !slices.Equal(single, sharded) {
		t.Errorf("%d firings on one shard differ from %d on four", len(single), len(sharded))
	}
	policies := oracle.Policies{DropStale: true, DropDuplicates: true}
	if report, err := oracle.Check(expected, policies.Kept(flood.New(cfg).Replay()), single); err != nil || !report.Clean() {
		t.Errorf("%+v, %v", report, err)
	}
	if len(single) < 5000 || apart < 100 {
		t.Errorf("%d firings, %d pairs across shards", len(single), apart)
	}
}

// TestTicksAreForwardedWhilePairsNeedThem uses pairs with two primary symbols of one
// shard and an other symbol of a different one.
func TestTicksAreForwardedWhilePairsNeedThem(t *testing.T) {
	log := firelog.New(firelog.Config{})
	e, shutdown := start(t, testSettings(), log)
	byShard := map[int][]string{}
	for i := range 20 {
		name := fmt.Sprintf("S%d", i)
		from, _ := e.placement.ofRules(name)
		byShard[from] = append(byShard[from], name)
	}
	shards := slices.Sorted(maps.Keys(byShard))
	primaries, other := byShard[shards[0]], byShard[shards[1]][0]

	pair := func(id, primary string) *domain.Rule {
		r := every(id, primary, 0)
		r.Pair = &domain.PairSpec{OtherSymbol: other}
		return r
	}
	create := func(r *domain.Rule) {
		t.Helper()
		if _, err := e.CreateRules(t.Context(), []*domain.Rule{r}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(id string) domain.RuleAck {
		t.Helper()
		ack, err := e.DeleteRule(t.Context(), "u1", id)
		if err != nil {
			t.Fatal(err)
		}
		return ack
	}
	n := 0
	send := func(symbol string, p float64) {
		t.Helper()
		n++
		ingest(t, e, strings.NewReader(price(symbol, n, p)+"\n"))
	}

	create(pair("a", primaries[0]))
	create(pair("b", primaries[1]))
	send(primaries[1], 100)
	send(other, 90) // the baseline is 10
	remove("a")
	send(other, 110) // n = 3, b fires
	create(every("b", primaries[1], 1e9))
	send(other, 90) // not forwarded: the update has ended the last pair
	create(pair("b", primaries[1]))
	send(other, 110) // the baseline: what came before the pair is unknown
	send(other, 90)  // n = 6, b fires
	if ack := remove("b"); ack.N != 1 || ack.OtherN != 6 {
		t.Errorf("ack of the deletion: %+v", ack)
	}
	send(other, 110) // not forwarded
	shutdown()

	want := []oracle.Fire{
		{RuleID: "b", Symbol: primaries[1], FireNo: 1, N: 3},
		{RuleID: "b", Symbol: primaries[1], FireNo: 2, N: 6, Up: true},
	}
	if got := fires(t, log); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if s := e.Stats(); s.Ticks != 7 || s.ForeignTicks != 4 {
		t.Errorf("%d ticks and %d foreign ones, want 7 and 4", s.Ticks, s.ForeignTicks)
	}
}
