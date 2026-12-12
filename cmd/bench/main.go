// Command bench floods the alert engine and checks that every alert arrives exactly
// once. The engine runs in this process and reads the feed from memory, but its rules
// and its alerts go over HTTP on the loopback interface. The environment variables of
// cmd/td-alerts apply, except for those of the feed, the address and the rule store.
// With -flood-url the feed comes from a cmd/flood process instead, which must have been
// started with -runs 0 and decides about the ticks.
// The exit code is 1 if anything is wrong.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"sync"
	"time"

	"td-alerts/cmd/internal/service"
	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/adapters/transport/inproc"
	"td-alerts/internal/app"
	"td-alerts/internal/flood"
	"td-alerts/internal/oracle"
)

const (
	tsStep  = time.Millisecond // event time between two ticks
	gapProb = 0.001
	// changers is how many rule changes are made at the same time.
	changers = 8
	// stall is how long nothing may arrive before missing alerts are given up.
	stall = 30 * time.Second
)

type options struct {
	ticks, symbols, rate, connections int
	skew                              float64

	rules, wildcard, churn int
	reachable              float64
	storm                  bool

	clients, reconnects int

	seed           uint64
	floodURL, feed string

	cpuProfile string
	json       bool
}

func parseOptions() (options, error) {
	var o options
	flag.IntVar(&o.ticks, "ticks", 1_000_000, "ticks in total")
	flag.IntVar(&o.symbols, "symbols", 100, "symbols in the feed")
	flag.IntVar(&o.rate, "rate", 0, "ticks per second, 0 = unlimited")
	flag.IntVar(&o.connections, "connections", 1, "feed connections; each symbol stays on one")
	flag.Float64Var(&o.skew, "skew", 0, "share of the ticks and of the rules on the first symbol, 0 = an equal share")
	flag.IntVar(&o.rules, "rules", 10_000, "rules created before the flood")
	flag.IntVar(&o.wildcard, "wildcard", 0, "wildcard rules; with -churn half are added and half are deleted during the flood")
	flag.IntVar(&o.churn, "churn", 500, "rules added and rules deleted during the flood")
	flag.Float64Var(&o.reachable, "reachable", 1, "share of the rules whose level the prices can reach")
	flag.BoolVar(&o.storm, "storm", false, "all rules fire on every crossing: each tick gives about rules/symbols/1000 alerts")
	flag.IntVar(&o.clients, "clients", 4, "alert streams; the rules are divided between their owners")
	flag.IntVar(&o.reconnects, "reconnects", 0, "connections of clients to cut during the flood")
	flag.Uint64Var(&o.seed, "seed", 1, "seed of the flood, the rules and the cuts")
	flag.StringVar(&o.floodURL, "flood-url", "", "read the feed of the cmd/flood at this http:// URL; its flags replace -ticks, -symbols, -rate, -connections and -skew")
	flag.StringVar(&o.feed, "feed", "ws", "format of the feed from -flood-url: ws, ndjson or sse")
	flag.StringVar(&o.cpuProfile, "cpuprofile", "", "write a CPU profile of the flood to this file")
	flag.BoolVar(&o.json, "json", false, "print the report as JSON")
	flag.Parse()
	switch {
	case flag.NArg() > 0:
		return o, fmt.Errorf("unexpected argument %q", flag.Arg(0))
	case o.ticks < 1 || o.ticks > math.MaxUint32:
		return o, errors.New("-ticks: must be between 1 and 4294967295")
	case o.symbols < 1 || o.connections < 1 || o.clients < 1:
		return o, errors.New("-symbols, -connections and -clients must be positive")
	case o.rate < 0 || o.rules < 0 || o.wildcard < 0 || o.churn < 0 || o.reconnects < 0:
		return o, errors.New("a count must not be negative")
	case o.skew < 0 || o.skew > 1 || o.reachable < 0 || o.reachable > 1:
		return o, errors.New("-skew and -reachable must be between 0 and 1")
	}
	return o, nil
}

func main() {
	o, err := parseOptions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(2)
	}
	r, err := run(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
	if err := r.print(os.Stdout, o.json); err != nil || len(r.Problems) > 0 {
		os.Exit(1)
	}
}

// run returns an error if the run could not be completed. What went wrong in a
// completed run is in the report.
func run(o options) (*report, error) {
	dir, err := os.MkdirTemp("", "td-alerts-bench-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	settings, err := app.LoadSettings()
	if err != nil {
		return nil, err
	}
	settings.HTTPAddr, settings.RulesDB = "127.0.0.1:0", filepath.Join(dir, "rules.db")
	settings.Feed = "none"

	cfg := flood.Config{
		Seed: o.seed, Symbols: o.symbols, Ticks: o.ticks, Rate: o.rate,
		Skew: o.skew, GapProb: gapProb, TSStep: tsStep,
	}
	var remote *external
	if o.floodURL != "" {
		if remote, err = connectTo(o.floodURL, o.feed, &settings); err != nil {
			return nil, err
		}
		cfg = remote.config
		o.ticks, o.symbols, o.rate, o.connections, o.skew = cfg.Ticks, cfg.Symbols, cfg.Rate, cfg.Parts, cfg.Skew
	}
	generator := flood.New(cfg)
	b := &bench{options: o, remote: remote, rules: planRules(o, generator.Symbols())}

	if b.service, err = service.New(settings); err != nil {
		return nil, err
	}
	base := "http://" + b.service.Addr()
	b.api = &api{base: base, client: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: changers}}}
	for i := range o.clients {
		b.subscribers = append(b.subscribers, newSubscriber(base, owner(i), o.seed+uint64(i)))
	}

	ops := b.api.changeOps(b.rules)
	rng := rand.New(rand.NewPCG(o.seed, 3))
	for i := range o.reconnects {
		ops = append(ops, op{rng.IntN(o.ticks), b.subscribers[i%o.clients].cut})
	}
	sortOps(ops)
	b.schedule = newSchedule(ops)
	if remote == nil {
		if b.feeds, err = newFeeds(cfg, o.connections, b.schedule); err != nil {
			return nil, err
		}
	}

	if err := b.run(); err != nil {
		return nil, err
	}
	return b.report(generator)
}

type bench struct {
	options
	service     *service.Service
	api         *api
	rules       []*benchRule
	subscribers []*subscriber
	schedule    *schedule
	feeds       []*feed
	remote      *external // nil = the feeds are in this process

	start, evaluated time.Time // of the flood: its begin, and when all ticks were evaluated
	stats            app.Stats
	stalled          bool
	peakRSS          int64
}

// run returns when every subscriber has read its stream to the end.
func (b *bench) run() error {
	ctx, fail := context.WithCancelCause(context.Background())
	defer fail(nil)
	// spawn runs one part; its error ends the whole run.
	spawn := func(wg *sync.WaitGroup, part func() error) {
		wg.Go(func() {
			if err := part(); err != nil {
				fail(err)
			}
		})
	}

	serveCtx, shutDown := context.WithCancel(ctx)
	defer shutDown()
	var serving, streams sync.WaitGroup
	spawn(&serving, func() error { return b.service.Run(serveCtx) })
	for _, s := range b.subscribers {
		spawn(&streams, func() error { return s.run(ctx) })
	}

	err := b.flood(ctx, spawn)
	if err != nil {
		fail(err)
	}
	// The service ends the streams only when they have delivered the whole journal,
	// so this also brings to light what it sends beyond the expected number.
	// A connection that the client has opened but never used holds up the shutdown.
	b.api.client.CloseIdleConnections()
	shutDown()
	serving.Wait()
	streams.Wait()
	return context.Cause(ctx)
}

// flood returns when the subscribers have received as many alerts as the engine fired.
func (b *bench) flood(ctx context.Context, spawn func(*sync.WaitGroup, func() error)) error {
	if err := b.api.createInitial(ctx, b.rules); err != nil {
		return err
	}
	if b.cpuProfile != "" {
		f, err := os.Create(b.cpuProfile)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if err := pprof.StartCPUProfile(f); err != nil {
			return err
		}
		defer pprof.StopCPUProfile()
	}

	var changes, feeds sync.WaitGroup
	for range changers {
		spawn(&changes, func() error {
			for o := range b.schedule.due {
				if err := o.do(ctx); err != nil {
					return err
				}
			}
			return nil
		})
	}
	b.start = time.Now()
	for _, f := range b.feeds {
		spawn(&feeds, func() error {
			conn, err := inproc.New(f.fill).Open(ctx)
			if err != nil {
				return err
			}
			return b.service.Engine.Ingest(ctx, conn, framing.NDJSON())
		})
	}
	if b.remote != nil {
		spawn(&feeds, func() error { return b.remote.run(ctx, b.api, b.schedule) })
	}
	feeds.Wait()
	b.api.feedEnded.Store(true)
	if err := b.waitEvaluated(ctx); err != nil {
		return err
	}
	b.evaluated = time.Now()
	changes.Wait()
	return b.waitDelivered(ctx)
}

func (b *bench) waitEvaluated(ctx context.Context) error {
	for {
		s, err := b.api.stats(ctx)
		if err != nil {
			return err
		}
		if s.Ticks+s.ForeignTicks+s.Malformed >= uint64(b.ticks) {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}

func (b *bench) waitDelivered(ctx context.Context) error {
	last, lastChange := int64(-1), time.Now()
	for {
		var err error
		if b.stats, err = b.api.stats(ctx); err != nil {
			return err
		}
		received, settled := int64(0), true
		for _, s := range b.subscribers {
			received += s.received.Load()
			settled = s.settle() && settled
		}
		if settled && received >= int64(b.stats.Firings) {
			break
		}
		if received != last {
			last, lastChange = received, time.Now()
		}
		if time.Since(lastChange) > stall {
			b.stalled = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	var err error
	b.peakRSS, err = peakRSS()
	return err
}

// report compares what the subscribers have received with what the oracle expects.
func (b *bench) report(generator *flood.Generator) (*report, error) {
	byID := make(map[string]*benchRule, len(b.rules))
	rules := make([]oracle.Rule, 0, len(b.rules))
	for _, r := range b.rules {
		byID[r.ID] = r
		if !r.unseen {
			rules = append(rules, r.Rule)
		}
	}
	r := &report{
		Ticks: b.ticks, TicksPerSecond: float64(b.ticks) / b.evaluated.Sub(b.start).Seconds(),
		RuleChanges: b.api.changes.Load(), IngestBlockedNS: b.stats.IngestBlockedNS,
		TickToFlushNS: b.stats.TickToFlushNS, PeakRSS: b.peakRSS,
	}
	for _, f := range b.feeds {
		r.PreparedFeed += int64(len(f.prepared))
	}

	var latency app.HDR
	var lastAt int64
	var got []oracle.Fire
	for _, s := range b.subscribers {
		r.Reconnects += s.cuts
		r.Resyncs += s.resyncs
		lastAt = max(lastAt, s.lastAt)
		if s.disorder > 0 {
			r.problem("%s: %d alerts out of order: %q", s.url, s.disorder, s.samples)
		}
		got = slices.Grow(got, len(s.fires))
		for _, f := range s.fires {
			at := &s.slots[f.slot]
			got = append(got, oracle.Fire{RuleID: at.rule, Symbol: at.symbol, FireNo: f.fireNo, N: f.n, Up: f.up})
			if rule := byID[at.rule]; rule == nil || !rule.insertedAt(at.symbol, f.n) {
				latency.Record(f.took)
			}
		}
	}
	r.TickToReceiptNS = latency.Quantiles()
	if len(got) > 0 {
		r.AlertsPerSecond = float64(len(got)) / time.Unix(0, lastAt).Sub(b.start).Seconds()
	}

	checked, err := oracle.Check(rules, generator.Replay(), got)
	if err != nil {
		return nil, fmt.Errorf("oracle: %w", err)
	}
	r.Expected, r.Received = checked.Expected, checked.Got
	r.Duplicates, r.Missing, r.Unexpected = checked.Duplicates, checked.Missing, checked.Unexpected
	if !checked.Clean() {
		r.problem("duplicates %q, missing %q, unexpected %q",
			checked.FirstDuplicates, checked.FirstMissing, checked.FirstUnexpected)
	}
	if b.stalled {
		r.problem("the clients stopped at %d of %d alerts", len(got), b.stats.Firings)
	}
	if r.Resyncs > 0 {
		r.problem("%d resyncs", r.Resyncs)
	}
	if s := b.stats; s.Ticks != uint64(b.ticks) || s.WildcardOverflow > 0 {
		r.problem("%d ticks evaluated, %d malformed, %d foreign, wildcard_overflow %d",
			s.Ticks, s.Malformed, s.ForeignTicks, s.WildcardOverflow)
	}
	return r, nil
}

// insertedAt reports whether a firing on tick n is an insertion firing. These carry the
// receipt time of a tick that came long before the rule.
func (r *benchRule) insertedAt(symbol string, n uint64) bool {
	if r.Symbol == "*" {
		return r.FromBySymbol[symbol] == n
	}
	return r.From == n
}
