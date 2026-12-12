package app

import (
	"context"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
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
	activity   []feedActivity // by connection, empty without a feed
}

// feedActivity belongs to one of the FEED_CONNECTIONS and outlives its reconnects, so a
// feed that is down is silent too. So is one that the engine does not read because the
// shards are behind: ingest_blocked_ns and queue_depth tell the two apart.
type feedActivity struct {
	lastBytes atomic.Int64 // time of the latest read that gave any, at first of NewEngine, ns
	notices   notices      // used only by the goroutine of the connection
	_         [cacheLine]byte
}

// init makes the silence of every connection count from now on.
func (c *feedCounters) init(s *Settings) {
	if s.Feed == "none" {
		return
	}
	c.activity = make([]feedActivity, s.FeedConnections)
	for i := range c.activity {
		c.activity[i].lastBytes.Store(time.Now().UnixNano())
	}
}

func (c *feedCounters) silentNS() []int64 {
	now := time.Now().UnixNano()
	silent := make([]int64, len(c.activity))
	for i := range silent {
		silent[i] = max(now-c.activity[i].lastBytes.Load(), 0)
	}
	return silent
}

// activeConn notes when bytes arrive.
type activeConn struct {
	io.ReadWriteCloser
	activity *feedActivity
}

func (c activeConn) Read(p []byte) (int, error) {
	n, err := c.ReadWriteCloser.Read(p)
	if n > 0 {
		c.activity.lastBytes.Store(time.Now().UnixNano())
	}
	return n, err
}

// RunFeed ingests the feed that the settings name until ctx is done or the engine
// stops. It opens a connection again whenever one ends; what the feed sent in between
// is lost. The settings must name a feed other than none.
func (e *Engine) RunFeed(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(e.stopped, cancel)()

	if n := e.settings.FeedConnections; n > 1 {
		slog.Warn("FEED_CONNECTIONS is above 1: unless the server sends each symbol on only one of them, "+
			"every tick counts several times and alerts are wrong", "connections", n)
	}
	t, f := e.settings.feed()
	var connections sync.WaitGroup
	for i := range e.feed.activity {
		connections.Go(func() { e.keepConnected(ctx, t, f, &e.feed.activity[i]) })
	}
	connections.Wait()
}

func (s *Settings) feed() (ports.Transport, ports.Framing) {
	header := http.Header{}
	if name, value, ok := splitHeader(s.FeedHeader.Reveal()); ok {
		header.Set(name, value)
	}
	if s.Feed == "ws" {
		return ws.New(ws.Config{
			URL: s.FeedURL.Reveal(), Header: header, Subscribe: s.FeedSubscribe.Reveal(),
			Heartbeat: s.FeedHeartbeat.Reveal(), HeartbeatEvery: s.FeedHeartbeatEvery,
		}), framing.WebSocket()
	}
	t := httpstream.New(httpstream.Config{URL: s.FeedURL.Reveal(), Header: header})
	if s.Framing == "sse" {
		return t, framing.SSE()
	}
	return t, framing.NDJSON()
}

// keepConnected returns when ctx is done or the engine stops before it is ready.
func (e *Engine) keepConnected(ctx context.Context, t ports.Transport, f ports.Framing, a *feedActivity) {
	if e.waitReady(ctx) != nil {
		return
	}
	limit := 2 * minRetry
	for {
		gaveTicks, err := e.connect(ctx, t, f, a)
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
func (e *Engine) connect(ctx context.Context, t ports.Transport, f ports.Framing, a *feedActivity) (gaveTicks bool, err error) {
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
	return e.ingest(ctx, activeConn{conn, a}, f, &a.notices)
}
