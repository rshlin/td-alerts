// Package ports declares what the application needs from its adapters.
package ports

import (
	"context"
	"io"

	"td-alerts/internal/domain"
)

// Decoder turns one message into ticks.
type Decoder interface {
	// Decode appends 0..n ticks to dst. It must not retain msg.
	Decode(dst *domain.Batch, msg []byte) error
}

// Framer cuts the bytes of one connection into messages.
type Framer interface {
	// Next returns the first message in buf and how many bytes to consume.
	// advance == 0: more bytes are needed. msg == nil with advance > 0: skip them.
	Next(buf []byte) (msg []byte, advance int, err error)
}

// Framing creates a Framer per connection.
type Framing interface {
	// NewFramer gets the connection as w, for control replies.
	NewFramer(w io.Writer) Framer
}

// Transport opens connections to the feed.
type Transport interface {
	Open(ctx context.Context) (io.ReadWriteCloser, error)
}

// RuleStore persists rules. It is never used on the tick path.
type RuleStore interface {
	Put(ctx context.Context, rules []*domain.Rule) error
	Delete(ctx context.Context, owner, id string) error
	List(ctx context.Context, owner string) ([]*domain.Rule, error)
}

// Cursor is one subscriber's position in the Journal.
type Cursor interface {
	// Next copies ready SSE frames into dst[:0]. It blocks until there is data or
	// ctx is done. resync == true: the position was evicted.
	Next(ctx context.Context, dst []byte) (out []byte, recv []int64, resync bool, err error)
	// Commit must be called after the frames of the last Next were flushed.
	Commit()
	Close()
}

// Journal is the ordered log of all firings.
type Journal interface {
	// Append has a single caller and may block.
	Append(b *domain.FiringBatch, emitNS int64)
	// Open starts a cursor; owner "" means all owners.
	Open(owner string, lastEventID uint64, hasLast bool) Cursor
	// Owner interns name and registers the owner's cursor at the current head.
	Owner(name string) uint32
}
