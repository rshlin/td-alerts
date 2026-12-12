package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

// maxMessage ends a connection whose stream has no message boundaries before it
// uses up the memory.
const maxMessage = 64 << 20

var errTooLong = fmt.Errorf("a message is longer than %d bytes", maxMessage)

// connection is the state of one Ingest call.
type connection struct {
	router
	decoder ports.Decoder
	decoded *domain.Batch
	gave    bool // at least one tick
	notices *notices
}

func (e *Engine) newConnection(n *notices) *connection {
	return &connection{router: newRouter(e), decoder: e.newDecoder(), decoded: domain.NewBatch(e.settings.BatchTicks), notices: n}
}

// Ingest reads one connection until its end, which gives nil. It waits for Run to
// load the stored rules. When ctx is done or the engine stops, it returns after
// handing over what it has read; if rw is an io.Closer, it is closed then, because
// nothing else ends a blocked Read.
func (e *Engine) Ingest(ctx context.Context, rw io.ReadWriter, f ports.Framing) error {
	_, err := e.ingest(ctx, rw, f, new(notices))
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// ingest also reports whether the connection gave any ticks. Its error is never nil: it
// wraps io.EOF at the end of the connection.
func (e *Engine) ingest(ctx context.Context, rw io.ReadWriter, f ports.Framing, n *notices) (gaveTicks bool, err error) {
	if err := e.waitReady(ctx); err != nil {
		return false, err
	}
	if err := e.enter(); err != nil {
		return false, err
	}
	defer e.callers.Done()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(e.stopped, func() { cancel(ErrStopped) })()
	if c, ok := rw.(io.Closer); ok {
		defer context.AfterFunc(ctx, func() { _ = c.Close() })()
	}
	c := e.newConnection(n)
	err = c.read(ctx, rw, f.NewFramer(rw))
	if ctx.Err() != nil && !errors.Is(err, io.EOF) {
		err = context.Cause(ctx)
	}
	return c.gave, err
}

func (c *connection) read(ctx context.Context, rw io.Reader, framer ports.Framer) error {
	buf := make([]byte, c.engine.settings.ReadBuffer)
	n := 0 // buf[:n] is the start of an incomplete message
	for ctx.Err() == nil {
		if n == len(buf) {
			if n >= maxMessage {
				return errTooLong
			}
			buf = append(buf, make([]byte, min(n, maxMessage-n))...)
		}
		got, readErr := rw.Read(buf[n:])
		if got > 0 {
			used, err := c.consume(framer, buf[:n+got], time.Now().UnixNano())
			if err != nil {
				return fmt.Errorf("framing: %w", err)
			}
			n = copy(buf, buf[used:n+got])
		}
		if errors.Is(readErr, io.EOF) {
			return c.finish(framer, buf[:n])
		}
		if readErr != nil {
			return readErr
		}
	}
	return ctx.Err()
}

// finish completes a last line that has no line end. It returns io.EOF if nothing is left.
func (c *connection) finish(framer ports.Framer, rest []byte) error {
	if len(rest) == 0 {
		return io.EOF
	}
	rest = append(rest, '\n')
	used, err := c.consume(framer, rest, time.Now().UnixNano())
	if err != nil {
		return fmt.Errorf("framing: %w", err)
	}
	if used < len(rest) {
		return io.ErrUnexpectedEOF
	}
	return io.EOF
}

// consume sends the ticks of all complete messages in buf to the shards and returns
// how many bytes it has used.
func (c *connection) consume(framer ports.Framer, buf []byte, recv int64) (used int, err error) {
	c.begin()
	malformed, other := uint64(0), uint64(0)
	for used < len(buf) {
		msg, advance, frameErr := framer.Next(buf[used:])
		if frameErr != nil {
			err = frameErr
			break
		}
		if advance == 0 {
			break
		}
		used += advance
		if msg == nil {
			continue
		}
		ticks := len(c.decoded.Ticks)
		if c.decoder.Decode(c.decoded, msg) != nil {
			malformed++
			continue
		}
		if len(c.decoded.Ticks) == ticks {
			other++
			c.notices.log(msg, recv, &c.engine.settings)
			continue
		}
		if len(c.decoded.Ticks) >= c.engine.settings.BatchTicks {
			c.scatterDecoded(recv)
		}
	}
	c.scatterDecoded(recv)
	c.flush()
	if other > 0 {
		c.engine.other.Add(other)
	}
	if malformed > 0 {
		total := c.engine.malformed.Add(malformed)
		c.engine.logBadInput("malformed messages skipped", "total", total)
	}
	return used, err
}

func (c *connection) scatterDecoded(recv int64) {
	c.gave = c.gave || len(c.decoded.Ticks) > 0
	c.scatter(c.decoded, recv)
	c.decoded.Reset()
}

// logBadInput logs at most once a second. A decoder's error may quote the message, so
// it must not be passed here.
func (e *Engine) logBadInput(text string, args ...any) {
	now := time.Now().UnixNano()
	last := e.lastBadInput.Load()
	if now-last >= int64(time.Second) && e.lastBadInput.CompareAndSwap(last, now) {
		slog.Warn(text, args...)
	}
}
