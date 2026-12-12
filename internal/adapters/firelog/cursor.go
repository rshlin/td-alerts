package firelog

import (
	"context"
	"fmt"
	"sync"
	"time"

	"td-alerts/internal/ports"
)

// lossyNewest is how many firings one Next of a lossy cursor returns at most.
const lossyNewest = 20

// cursor is used by one goroutine, except for wakeup and what mu guards.
type cursor struct {
	log    *Log
	owner  *owner // nil = all owners
	lossy  bool
	set    *cursorSet
	wakeup chan struct{} // capacity 1
	recv   []int64       // reused by every Next
	opened uint64        // the head when the cursor was opened

	mu sync.Mutex // held while copying out of the log
	// scan is the position up to which the log has been looked through. It moves
	// to the head even when nothing on the way belonged to the owner.
	scan uint64
	// held is the position up to which the cursor no longer needs the log: scan
	// as of the last Commit.
	held      uint64
	aboveHead bool // the start position does not exist
	closed    bool
	inNext    bool
	pending   bool      // Next returned something that is not committed yet
	since     time.Time // when pending became true, or else the last sign of life
}

// Open implements ports.Journal. An owner not seen before is registered.
func (l *Log) Open(name string, lastEventID uint64, hasLast bool) ports.Cursor {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.newCursor(name)
	if c.owner != nil {
		c.owner.open++
	}
	head := l.head.Load()
	c.opened = head
	switch {
	case hasLast:
		c.scan = min(lastEventID, head)
		c.aboveHead = lastEventID > head
	case c.owner != nil:
		c.scan = c.owner.committed.Load()
	default:
		c.scan = head
	}
	l.register(c)
	return c
}

// newCursor needs mu.
func (l *Log) newCursor(name string) *cursor {
	if name == "" {
		return &cursor{set: &l.all}
	}
	idx := l.owner(name)
	o := (*l.owners.Load())[idx]
	return &cursor{set: &o.cursors, owner: o}
}

// OpenLossy implements ports.Journal. It fails only on a closed log.
func (l *Log) OpenLossy(name string) (ports.Cursor, error) {
	if l.closed() {
		return nil, ErrClosed
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.newCursor(name)
	c.lossy, c.scan = true, l.head.Load()
	l.register(c)
	return c, nil
}

// register needs mu.
func (l *Log) register(c *cursor) {
	c.log = l
	c.wakeup = make(chan struct{}, 1)
	c.held = c.scan
	c.since = l.cfg.Clock.Now()
	l.open[c] = struct{}{}
	c.set.add(c)
}

// Next implements ports.Cursor. It fills at most cap(dst) bytes, but returns at
// least one frame even if that is larger. recv is empty on resync.
func (c *cursor) Next(ctx context.Context, dst []byte) (out []byte, recv []int64, resync bool, err error) {
	for {
		// Looked at before the log, so that the last firings are still delivered.
		closed := c.log.closed()
		out, resync, err = c.poll(dst[:0])
		if err != nil {
			return out, nil, false, err
		}
		if len(out) > 0 {
			c.log.signal() // its write deadline starts now
			return out, c.recv, resync, nil
		}
		if closed {
			c.leave()
			return out, nil, false, ErrClosed
		}
		// The cursor is registered since Open, so an Append that poll missed
		// leaves a token in wakeup.
		select {
		case <-c.wakeup:
		case <-c.log.done:
		case <-ctx.Done():
			c.leave()
			return out, nil, false, ctx.Err()
		}
	}
}

// poll returns what is ready, if anything.
func (c *cursor) poll(dst []byte) (out []byte, resync bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return dst, false, ErrClosed
	}
	c.inNext = true
	c.recv = c.recv[:0]
	evicted := c.evicted()
	head := c.log.head.Load() // after evicted, so it is not below it
	switch {
	case c.lossy:
		c.scan = max(c.scan, evicted, c.beforeNewest(lossyNewest, head))
	case c.aboveHead || c.scan < evicted:
		c.aboveHead = false
		c.scan, c.held = head, head
		c.log.resyncs.Add(1)
		c.handOut()
		return fmt.Appendf(dst, "id: %d\nevent: resync\ndata: {\"head\":%d}\n\n", head, head), true, nil
	}
	if out = c.collect(dst, head); len(out) > 0 {
		c.handOut()
	} else if !c.pending {
		c.settle()
	}
	return out, false, nil
}

// evicted returns the latest evicted seq among those the cursor would deliver.
func (c *cursor) evicted() uint64 {
	if c.owner != nil {
		return c.owner.lost.Load()
	}
	return c.log.evicted.Load()
}

// beforeNewest returns a position with at most n firings between it and head.
func (c *cursor) beforeNewest(n int, head uint64) uint64 {
	if c.owner != nil {
		return c.owner.index.beforeNewest(n, head)
	}
	return head - min(head, uint64(n))
}

func (c *cursor) handOut() {
	c.inNext = false
	if !c.pending {
		c.pending = true
		c.since = c.log.cfg.Clock.Now()
	}
}

// settle records that everything up to scan was delivered. It needs mu: evict
// must not see the new held before the owner's position has moved.
func (c *cursor) settle() {
	if c.owner != nil && !c.lossy {
		c.owner.commit(c.scan)
	}
	c.held = c.scan
}

// leave ends a Next that returns nothing.
func (c *cursor) leave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inNext = false
	if !c.pending {
		c.since = c.log.cfg.Clock.Now()
	}
}

// Commit implements ports.Cursor.
func (c *cursor) Commit() {
	c.mu.Lock()
	c.settle()
	c.pending = false
	c.since = c.log.cfg.Clock.Now()
	c.mu.Unlock()
	c.log.signal()
}

// Close implements ports.Cursor.
func (c *cursor) Close() {
	l := c.log
	l.mu.Lock()
	if _, ok := l.open[c]; ok {
		delete(l.open, c)
		c.set.remove(c)
		if c.owner != nil && !c.lossy {
			c.owner.open--
			c.owner.idleSince = l.cfg.Clock.Now()
		}
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
	}
	l.mu.Unlock()
	l.signal()
}

// needs reports whether a firing up to last is still to be delivered, and until
// when the cursor is live if it does not move.
func (c *cursor) needs(last uint64, now time.Time) (needs bool, until time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.held >= last {
		return false, time.Time{}
	}
	if c.held < c.evicted() {
		return true, now // it gets a resync, so nothing is worth keeping for it
	}
	if c.owner != nil {
		if seqs := c.owner.index.after(c.held); len(seqs) == 0 || seqs[0] > last {
			return false, time.Time{}
		}
	}
	return true, c.deadline(now)
}

func (c *cursor) liveUntil(now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline(now)
}

// deadline needs mu. A cursor waiting in Next is not late: the next move is ours.
func (c *cursor) deadline(now time.Time) time.Time {
	switch {
	case c.lossy:
		return now
	case c.inNext && !c.pending:
		return now.Add(c.log.cfg.WriteDeadline)
	default:
		return c.since.Add(c.log.cfg.WriteDeadline)
	}
}

// waitForCopy returns when a copy that was going on has ended.
func (c *cursor) waitForCopy() {
	c.mu.Lock()
	defer c.mu.Unlock()
}

// collect appends the frames after scan to out until out is full or scan
// reaches head. It needs mu, and scan must not be evicted.
func (c *cursor) collect(out []byte, head uint64) []byte {
	limit := cap(out) // a first frame that is larger makes out grow
	var from *chunk
	// take reports whether seq still fitted.
	take := func(seq uint64) bool {
		if from == nil || seq >= from.end.Load() {
			from = c.log.chunks.find(func(k *chunk) bool { return seq < k.end.Load() })
		}
		frame, recv := from.frame(seq)
		if len(out) > 0 && len(out)+len(frame) > limit {
			return false
		}
		if seq <= c.opened {
			recv = 0 // it has waited for the client to connect
		}
		out = append(out, frame...)
		c.recv = append(c.recv, recv)
		c.scan = seq
		return true
	}
	if c.owner == nil {
		for c.scan < head {
			if !take(c.scan + 1) {
				break
			}
		}
		return out
	}
	for c.scan < head {
		seqs := c.owner.index.after(c.scan)
		if len(seqs) == 0 {
			c.scan = head
		}
		for _, seq := range seqs {
			if seq > head {
				c.scan = head
				break
			}
			if !take(seq) {
				return out
			}
		}
	}
	return out
}

// cursorSet holds the open cursors with the same filter, to be woken together.
type cursorSet struct {
	mu      sync.Mutex
	cursors map[*cursor]struct{}
}

func (s *cursorSet) add(c *cursor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cursors == nil {
		s.cursors = map[*cursor]struct{}{}
	}
	s.cursors[c] = struct{}{}
}

func (s *cursorSet) remove(c *cursor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.cursors, c)
}

func (s *cursorSet) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.cursors {
		select {
		case c.wakeup <- struct{}{}:
		default: // it has not taken the previous token yet
		}
	}
}
