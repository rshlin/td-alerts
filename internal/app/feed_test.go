package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/oracle"
)

// openFunc is a transport.
type openFunc func(ctx context.Context) (io.ReadWriteCloser, error)

func (f openFunc) Open(ctx context.Context) (io.ReadWriteCloser, error) { return f(ctx) }

// cutConn delivers rest in small pieces and then fails with end.
type cutConn struct {
	choppy
	end     error
	onClose func()
}

func (c *cutConn) Read(p []byte) (int, error) {
	n, err := c.choppy.Read(p)
	if err != nil {
		err = c.end
	}
	return n, err
}

func (c *cutConn) Write(p []byte) (int, error) { return len(p), nil }

func (c *cutConn) Close() error {
	c.onClose()
	return nil
}

// TestReconnectKeepsSymbolOrder cuts the connection within messages. Every tick crosses
// the level, so a tick that is lost, repeated or late changes the firings.
func TestReconnectKeepsSymbolOrder(t *testing.T) {
	const ticks = 5000
	synctest.Test(t, func(t *testing.T) {
		rng := rand.New(rand.NewPCG(1, 0))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		next, connections, open := 1, 0, false
		transport := openFunc(func(context.Context) (io.ReadWriteCloser, error) {
			if open {
				t.Error("a new connection while the old one is open")
			}
			connections++
			if connections%5 == 0 {
				return nil, errors.New("refused")
			}
			if next > ticks {
				cancel()
				return nil, ctx.Err()
			}
			open = true
			var sent []byte
			for range 1 + rng.IntN(300) {
				if next <= ticks {
					sent = append(sent, price("A", next, 99+2*float64(next%2))+"\n"...)
					next++
				}
			}
			lost := price("A", next, 99+2*float64(next%2))
			sent = append(sent, lost[:rng.IntN(len(lost)-1)]...)
			end := []error{io.EOF, io.ErrUnexpectedEOF}[rng.IntN(2)]
			return &cutConn{choppy{sent, rng}, end, func() { open = false }}, nil
		})

		settings := testSettings()
		settings.BatchTicks = 8
		log := firelog.New(firelog.Config{})
		e, shutdown := start(t, settings, log, every("r", "A", 100))
		e.keepConnected(ctx, transport, framing.NDJSON(), new(feedActivity))
		shutdown()

		want := make([]oracle.Fire, ticks-1)
		for i := range want {
			want[i] = oracle.Fire{RuleID: "r", Symbol: "A", FireNo: uint64(i + 1), N: uint64(i + 2), Up: i%2 == 1}
		}
		if got := fires(t, log); !slices.Equal(got, want) {
			t.Errorf("%d firings after %d connections, want the %d in tick order", len(got), connections, len(want))
		}
	})
}

// The waits grow while the feed gives no ticks, stay within their limits, and start
// again after a connection that gave some.
func TestReconnectBacksOff(t *testing.T) {
	const failures = 200
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var waits []time.Duration
		failed := time.Now()
		transport := openFunc(func(context.Context) (io.ReadWriteCloser, error) {
			waits = append(waits, time.Since(failed))
			failed = time.Now()
			feed := `{"event":"subscribe-status","status":"error"}` + "\n"
			switch len(waits) {
			case failures + 1:
				feed = price("A", 1, 100) + "\n"
			case failures + 2:
				cancel()
			}
			rng := rand.New(rand.NewPCG(1, 0))
			return &cutConn{choppy{[]byte(feed), rng}, io.EOF, func() {}}, nil
		})
		e, shutdown := start(t, testSettings(), firelog.New(firelog.Config{}))
		e.keepConnected(ctx, transport, framing.NDJSON(), new(feedActivity))
		shutdown()

		total := time.Duration(0)
		for i, wait := range waits[1:] {
			if wait < 100*time.Millisecond || wait > 5*time.Second {
				t.Errorf("wait %d is %v", i, wait)
			}
			total += wait
		}
		if mean := total / failures; mean < 2*time.Second {
			t.Errorf("the mean wait is %v: it did not grow", mean)
		}
		if first, last := waits[1], waits[failures+1]; max(first, last) > 200*time.Millisecond {
			t.Errorf("waits of %v at first and %v after a tick, want at most 200ms", first, last)
		}
		if distinct := slices.Compact(slices.Sorted(slices.Values(waits))); len(distinct) < failures/2 {
			t.Errorf("only %d different waits: no jitter", len(distinct))
		}
	})
}

// A feed that says nothing looks the same to a monitor whether it is connected or not.
func TestStatsShowASilentFeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		settings := testSettings()
		settings.Feed, settings.FeedConnections = "ws", 2
		e, shutdown := start(t, settings, firelog.New(firelog.Config{}))
		ctx, cancel := context.WithCancel(t.Context())
		conns := make(chan net.Conn)
		transport := openFunc(func(ctx context.Context) (io.ReadWriteCloser, error) {
			select {
			case c := <-conns:
				return c, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			e.keepConnected(ctx, transport, framing.NDJSON(), &e.feed.activity[1])
		}()
		check := func(when string, first, second time.Duration) {
			t.Helper()
			synctest.Wait()
			if got, want := e.Stats().FeedSilentNS, []int64{int64(first), int64(second)}; !slices.Equal(got, want) {
				t.Errorf("%s: silent for %v, want %v", when, got, want)
			}
		}

		time.Sleep(time.Minute)
		check("never connected", time.Minute, time.Minute)
		ours, theirs := net.Pipe()
		conns <- ours
		time.Sleep(time.Second)
		check("connected without bytes", 61*time.Second, 61*time.Second)
		if _, err := io.WriteString(theirs, `{"event":"heartbeat"}`); err != nil {
			t.Fatal(err)
		}
		check("bytes have come", 61*time.Second, 0)
		time.Sleep(30 * time.Second)
		_ = theirs.Close()
		time.Sleep(30 * time.Second)
		check("disconnected", 121*time.Second, time.Minute)
		cancel()
		<-stopped
		shutdown()
	})
}

type endless struct{ read int }

func (r *endless) Read(p []byte) (int, error) {
	r.read += len(p)
	return len(p), nil
}

func TestStreamWithoutBoundariesEnds(t *testing.T) {
	s := testSettings()
	s.ReadBuffer = 300_000 // no power of two times this is the limit
	e, shutdown := start(t, s, firelog.New(firelog.Config{}))
	defer shutdown()
	r := &endless{}
	err := e.Ingest(t.Context(), stream{r, io.Discard}, framing.NDJSON())
	if err == nil || r.read != 64<<20 {
		t.Errorf("ended after %s with %v, want an error at 64 MiB", fmt.Sprint(r.read), err)
	}
}
