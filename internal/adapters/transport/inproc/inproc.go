// Package inproc is a feed that is produced inside the process.
package inproc

import (
	"context"
	"io"
	"sync/atomic"

	"td-alerts/internal/ports"
)

// Fill writes the next bytes of the stream into dst and reports whether they were
// the last ones. It may block. n == 0 without done means that dst is too small.
type Fill func(dst []byte) (n int, done bool)

type transport struct{ fill Fill }

// New returns a transport for a single connection, which reads straight from fill.
func New(fill Fill) ports.Transport { return transport{fill} }

func (t transport) Open(context.Context) (io.ReadWriteCloser, error) {
	return &conn{fill: t.fill}, nil
}

type conn struct {
	fill   Fill
	done   bool
	closed atomic.Bool
}

func (c *conn) Read(p []byte) (int, error) {
	switch {
	case c.closed.Load():
		return 0, io.ErrClosedPipe
	case c.done:
		return 0, io.EOF
	}
	n, done := c.fill(p)
	c.done = done
	if n == 0 && !done {
		return 0, io.ErrShortBuffer
	}
	return n, nil
}

// Write discards the control replies of a framer.
func (c *conn) Write(p []byte) (int, error) { return len(p), nil }

// Close does not interrupt a fill that is blocked.
func (c *conn) Close() error {
	c.closed.Store(true)
	return nil
}
