package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"td-alerts/app/platform/secret"
	"td-alerts/app/stream/domain"
)

// Stream is the durable stream the feed writes to (stream/service.Stream).
type Stream interface {
	// OnTick applies one live tick and commits what must be committed at once.
	OnTick(ctx context.Context, tick domain.Tick) error
	// Forget erases the previous tick of the symbols in memory and on disk.
	Forget(ctx context.Context, symbols []string) error
	// Resume marks the symbols subscribed again: a gap since their previous
	// tick warms up the pairs it crossed.
	Resume(symbols []string)
}

// FeedMetrics is what the feed records besides the client's Metrics.
type FeedMetrics interface {
	Metrics
	TickApplied()
	TickDropped(reason string)
	DataAge(d time.Duration)
}

// FeedDeps are the optional collaborators of a Feed; the zero value works.
type FeedDeps struct {
	Now     func() time.Time // [time.Now]
	Log     *slog.Logger     // [slog.Default()]
	Metrics FeedMetrics      // [none]
}

// Feed runs the WebSocket client for the stream engine: the engine's wanted
// symbols drive the subscriptions, every received tick goes to the stream, an
// ended subscription erases the symbol's previous tick, and a confirmed one
// (again after a drop, a restart or a lost slot) is a possible gap the stream
// warms up.
type Feed struct {
	client *Client
	stream Stream
	wanted func() map[string]int
	log    *slog.Logger
	met    FeedMetrics

	refreshMu sync.Mutex
}

// NewFeed builds a feed. wanted returns the live symbols with their rule
// counts (stream/service.Engine.Wanted); it is read at start and on Refresh.
func NewFeed(cfg Config, apiKey secret.Secret, stream Stream, wanted func() map[string]int, deps FeedDeps) *Feed {
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	f := &Feed{stream: stream, wanted: wanted, log: deps.Log.With("component", "stream-feed"), met: deps.Metrics}
	cdeps := Deps{Now: deps.Now, Log: deps.Log, OnUnsubscribed: f.forget, OnSubscribed: stream.Resume}
	if deps.Metrics != nil {
		cdeps.Metrics = deps.Metrics
	}
	f.client = New(cfg, apiKey, f.onTick, cdeps)
	return f
}

// Refresh reads the wanted symbols again, after a rule was created or deleted.
// The client sends the difference on its next reconcile, at most once per
// ReconcileEvery. The read and the hand-over happen under one lock, so the
// last caller always leaves the newest set.
func (f *Feed) Refresh() {
	f.refreshMu.Lock()
	defer f.refreshMu.Unlock()
	f.client.Want(f.wanted())
}

// Run subscribes the wanted symbols and keeps the connection until ctx is
// done; it returns nil once the client has stopped, so a shutdown is not an error.
func (f *Feed) Run(ctx context.Context) error {
	f.Refresh()
	if err := f.client.Run(ctx); ctx.Err() == nil {
		return err
	}
	return nil
}

// Ready is the "feed" readiness check: nil while connected. Symbols waiting
// for a slot do not make the feed unready; their count is a metric.
func (f *Feed) Ready(context.Context) error {
	if !f.client.Connected() {
		return errors.New("stream feed is not connected")
	}
	return nil
}

// onTick hands every tick to the stream, whatever its timestamp: a tick of an
// older minute is a correction, which the engine decides about.
func (f *Feed) onTick(ctx context.Context, t domain.Tick) {
	err := f.stream.OnTick(ctx, t)
	switch {
	case err == nil:
		if f.met != nil {
			f.met.TickApplied()
			// The feed timestamp is the start of the price's minute, so this is
			// the age since that minute started (0–60 s plus delivery delay).
			f.met.DataAge(t.ReceivedAt.Sub(t.TS))
		}
	case errors.Is(err, domain.ErrOutOfOrder):
		if f.met != nil {
			f.met.TickDropped("out_of_order")
		}
		f.log.Debug("live tick dropped", "symbol", t.Symbol, "err", err)
	case ctx.Err() != nil:
		// Shutting down or reconnecting: the tick was not applied.
	default:
		// A failed commit already stopped the process through the stream's fatal.
		f.log.Error("live tick not applied", "symbol", t.Symbol, "err", err)
	}
}

// forget erases the previous tick of symbols that were unsubscribed because no
// rule wants them any more (never on a drop or a shutdown, see
// Deps.OnUnsubscribed). It runs in order with the ticks or after the reader
// stopped, and commits even while the session is stopping.
func (f *Feed) forget(symbols []string) {
	if err := f.stream.Forget(context.Background(), symbols); err != nil {
		f.log.Error("previous ticks not forgotten", "symbols", symbols, "err", err)
	}
}
