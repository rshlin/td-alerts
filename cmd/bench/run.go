package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sync"
	"sync/atomic"
	"time"

	"td-alerts/cmd/internal/service"
	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/adapters/transport/inproc"
	"td-alerts/internal/app"
	"td-alerts/internal/flood"
	"td-alerts/internal/oracle"
)

var errStalled = errors.New("stalled")

type bench struct {
	options
	policies    oracle.Policies // in effect
	service     *service.Service
	api         *api
	rules       []*benchRule
	subscribers []*subscriber
	stuck       *subscriber // nil = none; it is not one of subscribers, which must get everything
	schedule    *schedule
	feeds       []*feed
	remote      *external      // nil = the feeds are in this process
	callers     sync.WaitGroup // the goroutines that create and delete rules

	start, evaluated atomic.Int64 // when the flood began and when its last tick was evaluated, ns

	// Set at the end of the run.
	stats        app.Stats
	stall        string // where a run without progress stood, "" = it ended by itself
	peakRSS      int64
	longestPause time.Duration // without a tick evaluated or an alert fired, during the flood
	peakLogBytes int64
	logLimit     int64
	collections  uint32        // of garbage during the flood
	cpu          time.Duration // that the process used during the flood
	pauseLimit   time.Duration // with a stuck client
}

// run returns an error if something broke the run off. What went wrong in a completed
// or stalled run is in the report.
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
	settings.DropStale = settings.DropStale || o.dropStale
	settings.DropDuplicates = settings.DropDuplicates || o.dropDuplicates

	if o.logBytes > 0 {
		settings.LogBytes = o.logBytes
	}
	if o.grace > 0 {
		settings.Grace = o.grace
	}
	if o.writeDeadline > 0 {
		settings.WriteDeadline = o.writeDeadline
	}
	if o.slowClient {
		o.clients++ // the last one
	}

	cfg := flood.Config{
		Seed: o.seed, Symbols: o.symbols, Ticks: o.ticks, Rate: o.rate,
		Skew: o.skew, GapProb: gapProb, TSStep: tsStep, Late: o.late, Duplicate: o.duplicates,
	}
	var remote *external
	if o.floodURL != "" {
		if remote, err = connectTo(o.floodURL, o.feed, &settings); err != nil {
			return nil, err
		}
		cfg = remote.config
		o.ticks, o.symbols, o.rate, o.connections, o.skew = cfg.Ticks, cfg.Symbols, cfg.Rate, cfg.Parts, cfg.Skew
	}
	if o.pairs > 0 && o.connections > 1 {
		return nil, errors.New("-pairs: the order of two symbols is defined only with one connection")
	}
	generator := flood.New(cfg)
	b := &bench{
		options: o, remote: remote, rules: planRules(o, generator.Symbols()), logLimit: int64(settings.LogBytes),
		pauseLimit: settings.WriteDeadline + time.Second,
		policies:   oracle.Policies{DropStale: settings.DropStale, DropDuplicates: settings.DropDuplicates},
	}

	if b.service, err = service.New(settings); err != nil {
		return nil, err
	}
	base := "http://" + b.service.Addr()
	b.api = &api{base: base, client: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: changers}}}
	for i := range o.clients {
		b.subscribers = append(b.subscribers, newSubscriber(base, owner(i), o.seed+uint64(i)))
	}

	b.subscribers[o.clients-1].slow = o.slowClient
	if o.silentClient {
		b.subscribers = append(b.subscribers, newSubscriber(base, silentOwner, o.seed))
	}

	ops := b.api.changeOps(b.rules)
	if o.stuckClient {
		b.stuck = newSubscriber(base, owner(0), o.seed)
		b.stuck.released = make(chan struct{})
		ops = append(ops, op{o.ticks * 3 / 4, b.stuck.release})
	}
	rng := rand.New(rand.NewPCG(o.seed, 3))
	for i := range o.reconnects {
		// Early enough for more bytes to come, which a cut needs.
		ops = append(ops, op{rng.IntN(max(o.ticks*19/20, 1)), b.subscribers[i%o.clients].cut})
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

// run returns when every subscriber has read its stream to the end, or when nothing has
// moved for stallAfter. Then it leaves behind whatever does not react to its context.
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
	if b.stuck != nil {
		spawn(&streams, func() error { return b.stuck.run(ctx) })
	}
	if b.lossyClient {
		spawn(&streams, func() error { return b.abandonPage(ctx, serveCtx) })
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if err := b.flood(ctx, spawn); err != nil {
			fail(err)
		}
		// The service ends the streams only when they have delivered the whole journal,
		// so this also brings to light what it sends beyond the expected number.
		shutDown()
		serving.Wait()
		streams.Wait()
	}()

	if !b.watch(finished) {
		b.stall = b.position()
		fail(errStalled)
		streams.Wait()
		b.callers.Wait()
		pprof.StopCPUProfile()
	}
	if err := context.Cause(ctx); err != nil && !errors.Is(err, errStalled) {
		return err
	}
	b.stats = b.service.Engine.Stats()
	var err error
	b.peakRSS, err = peakRSS()
	return err
}

// abandonPage reads a sampled stream for about a second, then only keeps it open until
// serving is done.
func (b *bench) abandonPage(ctx, serving context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.api.base+"/alerts/stream?lossy=1", http.NoBody)
	if err != nil {
		return err
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("lossy stream: %s", resp.Status)
	}
	if n, err := io.CopyN(io.Discard, resp.Body, 64<<10); err != nil && ctx.Err() == nil {
		return fmt.Errorf("lossy stream: ended after %d bytes, or the run was too short: %w", n, err)
	}
	<-serving.Done()
	return nil
}

// watch reports whether the run finished before it stopped making progress.
func (b *bench) watch(finished <-chan struct{}) bool {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	last, lastChange := int64(-1), time.Now()
	lastEngine, lastEngineChange := uint64(0), time.Now()
	for {
		select {
		case <-finished:
			return true
		case <-tick.C:
		}
		s := b.service.Engine.Stats()
		b.peakLogBytes = max(b.peakLogBytes, s.Journal.LogBytes)
		if engine := s.Ticks + s.Firings; engine != lastEngine || b.start.Load() == 0 {
			lastEngine, lastEngineChange = engine, time.Now()
		} else if b.evaluated.Load() == 0 {
			b.longestPause = max(b.longestPause, time.Since(lastEngineChange))
		}
		if p := b.progress(s); p != last {
			last, lastChange = p, time.Now()
		} else if time.Since(lastChange) >= stallAfter {
			return false
		}
	}
}

// progress grows with every useful step of any part, but not with polls of /stats or
// with reconnects, which go on when everything else stands still.
func (b *bench) progress(s app.Stats) int64 {
	p := int64(s.Ticks+s.ForeignTicks+s.Malformed+s.Firings) + b.api.done.Load()
	for _, f := range b.feeds {
		p += f.handedOver.Load()
	}
	for _, c := range b.subscribers {
		p += c.received.Load()
	}
	if b.stuck != nil {
		p += b.stuck.received.Load()
	}
	return p
}

func (b *bench) position() string {
	feeds := make([]int64, 0, len(b.feeds))
	clients := make([]int64, 0, len(b.subscribers))
	for _, f := range b.feeds {
		feeds = append(feeds, f.handedOver.Load())
	}
	for _, c := range b.subscribers {
		clients = append(clients, c.received.Load())
	}
	s := b.service.Engine.Stats()
	stuck := ""
	if b.stuck != nil && !b.stuck.settle() {
		stuck = "; the stuck client has not been disconnected and told of its loss, so the run may be too short for this log"
	}
	return fmt.Sprintf("no progress for %v: connections have read up to tick %d of %d, %d ticks evaluated, "+
		"shard queues %d, %d of %d rule changes acknowledged, %d alerts fired, received by client %d%s",
		stallAfter, feeds, b.ticks, s.Ticks, s.QueueDepth, b.api.done.Load(), b.api.wanted, s.Firings, clients, stuck)
}

// flood returns when the subscribers have received as many alerts as the engine fired.
func (b *bench) flood(ctx context.Context, spawn func(*sync.WaitGroup, func() error)) error {
	spawn(&b.callers, func() error { return b.api.createInitial(ctx, b.rules) })
	b.callers.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if b.profile != "" {
		stop, err := startProfile(b.profile)
		if err != nil {
			return err
		}
		defer stop()
	}
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	cpu := cpuTime()
	defer func() {
		b.cpu = cpuTime() - cpu
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		b.collections = after.NumGC - before.NumGC
	}()

	for range changers {
		spawn(&b.callers, func() error { return b.schedule.work(ctx) })
	}
	start := time.Now()
	b.start.Store(start.UnixNano())
	var feeds sync.WaitGroup
	for _, f := range b.feeds {
		f.generator.StartAt(start)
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
	b.evaluated.Store(time.Now().UnixNano())
	b.callers.Wait()
	return b.waitDelivered(ctx)
}

func (b *bench) waitEvaluated(ctx context.Context) error {
	for {
		s, err := b.api.stats(ctx)
		if err != nil {
			return err
		}
		if s.Ticks+s.Malformed >= uint64(b.ticks) {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}

func (b *bench) waitDelivered(ctx context.Context) error {
	for {
		stats, err := b.api.stats(ctx)
		if err != nil {
			return err
		}
		received, settled := int64(0), true
		for _, s := range b.subscribers {
			received += s.received.Load()
		}
		if received >= int64(stats.Firings) {
			for _, s := range b.subscribers {
				settled = s.settle() && settled
			}
			if b.stuck != nil {
				settled = b.stuck.settle() && settled
			}
			if settled {
				return nil
			}
		}
		time.Sleep(time.Millisecond)
	}
}
