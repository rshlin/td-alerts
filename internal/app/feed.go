package app

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/adapters/transport/httpstream"
	"td-alerts/internal/adapters/transport/ws"
	"td-alerts/internal/ports"
)

// The wait before a reconnect is random between minRetry and a limit that doubles from
// 2*minRetry to maxRetry.
const (
	minRetry = 100 * time.Millisecond
	maxRetry = 5 * time.Second
)

type feedCounters struct {
	connected  atomic.Int64
	failures   atomic.Uint64
	readBuffer atomic.Int64
}

// RunFeed ingests the feed that the settings name until ctx is done or the engine
// stops. It opens a connection again whenever one ends; what the feed sent in between
// is lost. The settings must name a feed other than none.
func (e *Engine) RunFeed(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(e.stopped, cancel)()

	t, f := e.settings.feed()
	var connections sync.WaitGroup
	for range e.settings.FeedConnections {
		connections.Go(func() { e.keepConnected(ctx, t, f) })
	}
	connections.Wait()
}

func (s *Settings) feed() (ports.Transport, ports.Framing) {
	if s.Feed == "ws" {
		return ws.New(ws.Config{
			URL: s.FeedURL, Header: s.FeedHeader, Subscribe: s.FeedSubscribe,
			Heartbeat: s.FeedHeartbeat, HeartbeatEvery: s.FeedHeartbeatEvery,
		}), framing.WebSocket()
	}
	t := httpstream.New(httpstream.Config{URL: s.FeedURL, Header: s.FeedHeader})
	if s.Framing == "sse" {
		return t, framing.SSE()
	}
	return t, framing.NDJSON()
}

// keepConnected returns when ctx is done or the engine stops before it is ready.
func (e *Engine) keepConnected(ctx context.Context, t ports.Transport, f ports.Framing) {
	if e.waitReady(ctx) != nil {
		return
	}
	limit := 2 * minRetry
	for {
		gaveTicks, err := e.connect(ctx, t, f)
		if ctx.Err() != nil {
			return
		}
		if gaveTicks {
			limit = 2 * minRetry
		}
		e.feed.failures.Add(1)
		wait := minRetry + rand.N(limit-minRetry)
		limit = min(2*limit, maxRetry)
		slog.Warn("feed disconnected", "err", err, "retry_in", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// connect ingests one connection. When it returns, the ticks of the connection are in
// the queues of the shards and the connection is closed, so the ticks of the next one
// come after them.
func (e *Engine) connect(ctx context.Context, t ports.Transport, f ports.Framing) (gaveTicks bool, err error) {
	conn, err := t.Open(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()
	if c, ok := conn.(interface{ ReadBufferSize() int }); ok {
		e.feed.readBuffer.Store(int64(c.ReadBufferSize()))
	}
	e.feed.connected.Add(1)
	defer e.feed.connected.Add(-1)
	return e.ingest(ctx, conn, f)
}
