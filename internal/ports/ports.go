// Package ports declares what the application needs from its adapters.
package ports

import (
	"context"
	"io"

	"td-alerts/internal/domain"
)

// Decoder turns one message into ticks.
type Decoder interface {
	// Decode appends 0..n ticks to dst. It must not retain msg. On error dst.Ticks
	// and dst.Long are left as they were. The error is logged, so it must not quote
	// msg, which may hold a key.
	Decode(dst *domain.Batch, msg []byte) error
}

// Framer cuts the bytes of one connection into messages.
type Framer interface {
	// Next returns the first message in buf and how many bytes to consume.
	// advance == 0: more bytes are needed. msg == nil with advance > 0: skip them.
	// msg is valid until the next call of Next or until the caller changes buf.
	// Next may modify buf in place.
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
	// ctx is done. resync == true: the position was evicted or is above the head;
	// out then holds exactly the complete resync frame, and the cursor continues
	// from the head named in it. Otherwise recv has FiringMeta.Recv of every frame, but
	// 0 for a firing that was in the journal before the cursor was opened. It is valid
	// until the next call of Next.
	// It returns an error only if nothing was consumed.
	Next(ctx context.Context, dst []byte) (out []byte, recv []int64, resync bool, err error)
	// Commit must be called after the frames of the last Next were flushed.
	Commit()
	Close()
}

// Journal is the ordered log of all firings.
type Journal interface {
	// Append has one caller at a time, not always the same goroutine, and may block. It
	// must not retain b: the caller owns b again on return.
	Append(b *domain.FiringBatch, emitNS int64)
	// Open starts a cursor; owner "" means all owners. docs/semantics.md, rules 22
	// and 23, defines the start position.
	Open(owner string, lastEventID uint64, hasLast bool) Cursor
	// OpenLossy starts a cursor at the current head; owner "" means all owners. It
	// never holds the log and never moves the owner's cursor. One Next returns at most
	// the 20 newest firings and skips the older ones without a resync.
	OpenLossy(owner string) (Cursor, error)
	// Owner interns name. Only the first call for a name registers the owner's
	// cursor, at the current head.
	Owner(name string) uint32
	// Stats may be called by anyone at any time.
	Stats() JournalStats
}

// JournalStats is a snapshot of a Journal's state and counters.
type JournalStats struct {
	Head         uint64 `json:"head"`           // seq of the latest firing
	FireNoErrors uint64 `json:"fire_no_errors"` // repeats and gaps in the fire_no of a slot
	LogBytes     int64  `json:"log_bytes"`      // memory held by the log
	Evicted      uint64 `json:"evicted"`        // firings no longer in the log
	Dropped      uint64 `json:"dropped"`        // firings that came too late to be stored: the log was closed
	Resyncs      uint64 `json:"resyncs"`        // resync events handed to cursors
	BlockedNs    int64  `json:"blocked_ns"`     // how long Append has waited for cursors
	// GraceHolders counts owners without a connection and stalled cursors, within
	// their grace period.
	GraceHolders int `json:"grace_holders"`
}
