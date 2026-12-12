package firelog

import (
	"context"
	"fmt"
	"sort"
	"sync"

	"td-alerts/internal/ports"
)

// cursor is used by one goroutine, except for wakeup.
type cursor struct {
	log    *Log
	owner  *owner // nil = all owners
	set    *cursorSet
	wakeup chan struct{} // capacity 1

	// scan is the position up to which the log has been looked through. It moves
	// to the head even when nothing on the way belonged to the owner.
	scan   uint64
	resync bool    // the start position does not exist
	recv   []int64 // reused by every Next
}

// Open implements ports.Journal. An owner not seen before is registered.
func (l *Log) Open(name string, lastEventID uint64, hasLast bool) ports.Cursor {
	c := &cursor{log: l, set: &l.all, wakeup: make(chan struct{}, 1)}
	if name != "" {
		idx := l.Owner(name)
		c.owner = l.owners.load()[idx]
		c.set = &c.owner.cursors
	}
	switch {
	case hasLast:
		head := l.head.Load()
		c.scan = min(lastEventID, head)
		c.resync = lastEventID > head
	case c.owner != nil:
		c.scan = c.owner.committed.Load()
	default:
		c.scan = l.head.Load()
	}
	c.set.add(c)
	return c
}

// Next implements ports.Cursor. It fills at most cap(dst) bytes, but returns at
// least one frame even if that is larger. recv has the receive time of each
// frame and is valid until the following call. On resync out is the resync
// event and recv is empty.
func (c *cursor) Next(ctx context.Context, dst []byte) (out []byte, recv []int64, resync bool, err error) {
	if c.resync {
		c.resync = false
		c.scan = c.log.head.Load()
		return fmt.Appendf(dst[:0], "id: %d\nevent: resync\ndata: {\"head\":%d}\n\n", c.scan, c.scan), nil, true, nil
	}
	for {
		// The cursor is registered since Open, so an Append that this load
		// misses leaves a token in wakeup.
		if head := c.log.head.Load(); head > c.scan {
			if out = c.collect(dst[:0], head); len(out) > 0 {
				return out, c.recv, false, nil
			}
		}
		select {
		case <-c.wakeup:
		case <-ctx.Done():
			return dst[:0], nil, false, ctx.Err()
		}
	}
}

// Commit implements ports.Cursor.
func (c *cursor) Commit() {
	if c.owner != nil {
		c.owner.commit(c.scan)
	}
}

// Close implements ports.Cursor.
func (c *cursor) Close() { c.set.remove(c) }

// collect appends the frames after scan to out until out is full or scan
// reaches head.
func (c *cursor) collect(out []byte, head uint64) []byte {
	limit := cap(out) // a first frame that is larger makes out grow
	c.recv = c.recv[:0]
	chunks := c.log.chunks.load()
	// take reports whether seq still fitted.
	take := func(seq uint64) bool {
		chunks = chunks[sort.Search(len(chunks)-1, func(i int) bool { return chunks[i+1].first > seq }):]
		frame, recv := chunks[0].frame(seq)
		if len(out) > 0 && len(out)+len(frame) > limit {
			return false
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

// cursorSet holds the open cursors with the same filter. The lock is held only
// to change or to signal the set, never while a cursor reads.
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
