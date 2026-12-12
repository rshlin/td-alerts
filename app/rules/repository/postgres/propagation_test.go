package postgres_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	rulespg "td-alerts/app/rules/repository/postgres"
	rulesservice "td-alerts/app/rules/service"
	"td-alerts/app/rules/worker"
	streamdomain "td-alerts/app/stream/domain"
	streamservice "td-alerts/app/stream/service"
)

// TestRuleCreatedOnBFiresOnA is the multi-instance propagation check: two
// instances (own pool, store and engine each) on one database. A rule created
// through B's rules service reaches A's engine through NOTIFY, well before the
// 30 s resync, and A alerts on it within 2 s; a delete on B stops it on A.
func TestRuleCreatedOnBFiresOnA(t *testing.T) {
	dsn, dbA := openDSN(t)
	// B is a second pool on A's schema, as a second pod is.
	dbB := openPool(t, dsn)

	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	parser := condition.NewParser(cat)
	engineA := streamservice.New(streamservice.DefaultConfig(), parser, streamservice.Deps{})
	engineB := streamservice.New(streamservice.DefaultConfig(), parser, streamservice.Deps{})
	storeA := rulespg.NewStore(dbA.Write, dbA.Read)
	storeB := rulespg.NewStore(dbB.Write, dbB.Read)
	ids := 0
	serviceB := rulesservice.New(storeB, parser, engineB, func() {}, time.Now, func() string { ids++; return fmt.Sprintf("rule-%d", ids) })

	remoteA := rulesservice.NewRemote(storeA, engineA, func() {})
	listening := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- worker.New(worker.Options{URL: dsn, Channel: rulespg.Channel}, worker.Handlers{
			Changed: remoteA.Changed,
			Resync: func(ctx context.Context) error {
				defer func() {
					select {
					case listening <- struct{}{}:
					default:
					}
				}()
				return remoteA.Resync(ctx)
			},
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("listener: %v", err)
		}
	})
	select {
	case <-listening:
	case <-time.After(10 * time.Second):
		t.Fatal("A's listener did not start")
	}

	const symbol = "EVAL:PROP"
	tick := 0
	// fires applies the prices to A, one tick each, and reports whether any alerted.
	fires := func(prices ...float64) bool {
		var ticks []streamdomain.Tick
		for _, p := range prices {
			tick++
			ticks = append(ticks, streamdomain.Tick{Symbol: symbol, Price: p, TS: time.Unix(1_800_000_000+int64(tick), 0).UTC()})
		}
		step, err := engineA.Apply(context.Background(), ticks)
		if err != nil {
			t.Fatal(err)
		}
		return len(step.Alerts) > 0
	}
	// within applies 99 then 101 to A until fired is want, for at most 2 s.
	within := func(want bool) time.Duration {
		start := time.Now()
		for time.Since(start) < 2*time.Second {
			if fires(99, 101) == want {
				return time.Since(start)
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("A's alerting did not become %v within 2 s", want)
		return 0
	}

	if fires(99, 101) {
		t.Fatal("A alerted before any rule exists")
	}
	cond := json.RawMessage(`{"left":{"price":{}},"op":"crosses_above","right":{"value":100}}`)
	id, err := serviceB.Create(context.Background(), "u1", "prop", []string{symbol}, cond)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("rule %s created on B reached A after %v", id, within(true))

	if err := serviceB.Delete(context.Background(), "u1", id); err != nil {
		t.Fatal(err)
	}
	t.Logf("delete on B reached A after %v", within(false))
}
