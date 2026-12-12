package firelog

import "time"

// makeRoom returns once the next firing, of o and size bytes long, fits within
// LogBytes. Firings up to seq are stored. It reports false if the log was closed.
func (l *Log) makeRoom(seq uint64, size int, o *owner) bool {
	var blockedAt time.Time
	for {
		need := int64(0)
		if l.tail == nil && (size > l.cfg.ChunkBytes || len(l.free) == 0 && !l.preparing) {
			need += chunkMemory(max(size, l.cfg.ChunkBytes))
		}
		if o.index.full() && len(l.freeIndex) == 0 {
			need += indexChunkBytes
		}
		if need == 0 || l.memory.Load()+need <= l.cfg.LogBytes {
			return true
		}
		// Free memory of the other kind goes first. But owners who fire at the same
		// rate empty their index chunks together: up to half of all may be free
		// for a moment and be needed again.
		if n := len(l.free); n > 0 {
			l.free[n-1] = nil
			l.free = l.free[:n-1]
			l.memory.Add(-chunkMemory(l.cfg.ChunkBytes))
			continue
		}
		surplus := int((need + indexChunkBytes - 1) / indexChunkBytes)
		if n := len(l.freeIndex); n >= surplus && n > l.indexChunks/2 {
			clear(l.freeIndex[n-surplus:])
			l.freeIndex = l.freeIndex[:n-surplus]
			l.indexChunks -= surplus
			l.memory.Add(-int64(surplus) * indexChunkBytes)
			continue
		}
		oldest := l.chunks.front()
		if oldest == nil || oldest == l.tail {
			return true
		}
		// Readers have to see everything they may be waited for.
		l.publish(seq)
		holdsUntil, held := l.evict(oldest)
		if !held {
			continue
		}
		if blockedAt.IsZero() {
			blockedAt = l.cfg.Clock.Now()
		}
		stop := l.cfg.Clock.At(holdsUntil, l.signal)
		select {
		case <-l.moved:
		case <-l.done:
		}
		stop()
		now := l.cfg.Clock.Now()
		l.blockedNs.Add(int64(now.Sub(blockedAt)))
		blockedAt = now
		if l.closed() {
			return false
		}
	}
}

// signal makes a waiting Append look at the cursors again. The token stays if
// it is not waiting, so a change between its look and its wait is not missed.
func (l *Log) signal() {
	select {
	case l.moved <- struct{}{}:
	default:
	}
}

// evict recycles the oldest chunk, unless a live cursor still needs it: then it
// returns when that cursor stops being live if it does not move.
//
// The order makes it safe. First the new limits (evicted, owner.lost) are
// published, then the mutex of every cursor that could be reading the chunk is
// taken once, then the chunk is recycled. A reader compares its position with
// the limits and copies under one hold of its mutex, so it either finished
// before or sees that its position is gone. Open waits on Log.mu meanwhile.
func (l *Log) evict(oldest *chunk) (holdsUntil time.Time, held bool) {
	last := oldest.end.Load() - 1
	l.stalled = l.stalled[:0]
	l.mu.Lock()
	now := l.cfg.Clock.Now()
	for c := range l.open {
		needs, until := c.needs(last, now)
		if !needs {
			continue
		}
		if until.After(now) {
			l.mu.Unlock()
			return until, true
		}
		l.stalled = append(l.stalled, c)
	}
	l.evicted.Store(last)
	owners := *l.owners.Load()
	for seq := last; seq >= oldest.first; seq-- {
		o := owners[oldest.owner[seq-oldest.first]]
		if o.lost.Load() < oldest.first {
			o.lost.Store(seq)
			l.losers = append(l.losers, o)
		}
	}
	for _, c := range l.stalled {
		c.waitForCopy()
	}
	l.mu.Unlock()

	for _, o := range l.losers {
		l.trim(&o.index, last)
	}
	l.losers = l.losers[:0]
	l.chunks.popFront()
	if len(oldest.data) == l.cfg.ChunkBytes {
		l.free = append(l.free, oldest)
	} else {
		l.memory.Add(-chunkMemory(len(oldest.data)))
	}
	return time.Time{}, false
}

// trim recycles the index chunks that have no seq above last.
func (l *Log) trim(x *index, last uint64) {
	for c := x.chunks.front(); c != nil && c.last() <= last; c = x.chunks.front() {
		x.chunks.popFront()
		if c == x.tail {
			x.tail = nil
		}
		l.freeIndex = append(l.freeIndex, c)
	}
}

func (l *Log) newIndexChunk() *indexChunk {
	if n := len(l.freeIndex); n > 0 {
		c := l.freeIndex[n-1]
		l.freeIndex = l.freeIndex[:n-1]
		return c
	}
	l.indexChunks++
	l.memory.Add(indexChunkBytes)
	return &indexChunk{}
}

// addChunk starts the chunk for firing first, which is size bytes long.
func (l *Log) addChunk(first uint64, size int) {
	var c *chunk
	switch n := len(l.free); {
	case size > l.cfg.ChunkBytes:
		c = newChunk(size)
		l.memory.Add(chunkMemory(size))
	case n > 0:
		c = l.free[n-1]
		l.free = l.free[:n-1]
	case l.preparing:
		c = <-l.prepared
		l.preparing = false
	default:
		c = newChunk(l.cfg.ChunkBytes)
		l.memory.Add(chunkMemory(l.cfg.ChunkBytes))
	}
	c.reset(first)
	l.tail, l.used, l.frames = c, 0, 0
	l.chunks.push(c)
}

// prepare allocates the next chunk in the background while the log may still
// grow, so that Append meets no page faults. Later chunks come from free.
func (l *Log) prepare() {
	memory := chunkMemory(l.cfg.ChunkBytes)
	if l.preparing || len(l.free) > 0 || l.memory.Load()+memory > l.cfg.LogBytes {
		return
	}
	l.preparing = true
	l.memory.Add(memory)
	go func() { l.prepared <- newChunk(l.cfg.ChunkBytes) }()
}
