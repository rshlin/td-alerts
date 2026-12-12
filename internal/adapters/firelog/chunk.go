package firelog

import (
	"math"
	"sort"
	"sync"
	"sync/atomic"
)

const (
	// minFrameBytes sizes the per-frame arrays of a chunk. Shorter frames are
	// allowed: the chunk then ends before its bytes are used up.
	minFrameBytes = 128
	// frameMetaBytes is what the per-frame arrays take for one frame.
	frameMetaBytes = 4 + 8 + 4
	pageBytes      = 16 << 10 // Apple silicon
	// indexChunkLen makes an indexChunk exactly indexChunkBytes long.
	indexChunkLen   = 511
	indexChunkBytes = 4 << 10
)

// chunk holds consecutive frames. Its slices never grow, and what belongs to a
// published seq does not change until the chunk is evicted.
type chunk struct {
	first uint64        // seq of frame 0
	end   atomic.Uint64 // seq after the last frame, MaxUint64 while the chunk is the tail
	ends  []uint32      // end of each frame in data
	recv  []int64
	owner []uint32
	data  []byte
}

// newChunk returns a chunk whose memory pages are all present.
func newChunk(size int) *chunk {
	frames := size/minFrameBytes + 1
	c := &chunk{
		ends:  make([]uint32, frames),
		recv:  make([]int64, frames),
		owner: make([]uint32, frames),
		data:  make([]byte, size),
	}
	clear(c.ends)
	clear(c.recv)
	clear(c.owner)
	for i := 0; i < size; i += pageBytes {
		c.data[i] = 0
	}
	return c
}

func chunkMemory(size int) int64 {
	return int64(size) + int64(size/minFrameBytes+1)*frameMetaBytes
}

func (c *chunk) reset(first uint64) {
	c.first = first
	c.end.Store(math.MaxUint64)
}

func (c *chunk) frame(seq uint64) (frame []byte, recv int64) {
	i := seq - c.first
	start := uint32(0)
	if i > 0 {
		start = c.ends[i-1]
	}
	return c.data[start:c.ends[i]], c.recv[i]
}

// index lists the seqs of one owner that are in the log, in ascending order.
type index struct {
	chunks deque[indexChunk]
	tail   *indexChunk // belongs to Append; nil = empty
}

type indexChunk struct {
	n    atomic.Uint64 // published length, never 0 while the chunk is in a deque
	seqs [indexChunkLen]uint64
}

func (c *indexChunk) last() uint64 { return c.seqs[c.n.Load()-1] }

func (x *index) full() bool { return x.tail == nil || x.tail.n.Load() == indexChunkLen }

func (x *index) add(seq uint64) {
	n := x.tail.n.Load()
	x.tail.seqs[n] = seq
	x.tail.n.Store(n + 1)
}

func (x *index) addChunk(c *indexChunk, seq uint64) {
	c.seqs[0] = seq
	c.n.Store(1)
	x.tail = c
	x.chunks.push(c)
}

// after returns the seqs that follow seq, up to the end of an index chunk. It
// is empty only if there are none.
func (x *index) after(seq uint64) []uint64 {
	c := x.chunks.find(func(c *indexChunk) bool { return c.last() > seq })
	if c == nil {
		return nil
	}
	seqs := c.seqs[:c.n.Load()]
	return seqs[sort.Search(len(seqs), func(i int) bool { return seqs[i] > seq }):]
}

// beforeNewest returns a position with at most n seqs between it and head. It
// holds the mutex of the deque, so that no chunk is recycled meanwhile.
func (x *index) beforeNewest(n int, head uint64) uint64 {
	x.chunks.mu.Lock()
	defer x.chunks.mu.Unlock()
	for i := x.chunks.n - 1; i >= 0; i-- {
		c := x.chunks.at(i)
		seqs := c.seqs[:c.n.Load()]
		seqs = seqs[:sort.Search(len(seqs), func(i int) bool { return seqs[i] > head })]
		if n < len(seqs) {
			return seqs[len(seqs)-n-1]
		}
		n -= len(seqs)
	}
	return 0
}

// deque is a ring of pointers. Append is the only one to change it; it
// allocates only to hold more elements than ever before.
type deque[T any] struct {
	mu    sync.Mutex
	ring  []*T
	lo, n int
}

func (d *deque[T]) at(i int) *T { return d.ring[(d.lo+i)%len(d.ring)] }

func (d *deque[T]) push(v *T) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.n == len(d.ring) {
		ring := make([]*T, max(4, 2*d.n))
		for i := range d.n {
			ring[i] = d.at(i)
		}
		d.ring, d.lo = ring, 0
	}
	d.ring[(d.lo+d.n)%len(d.ring)] = v
	d.n++
}

// front returns nil if the deque is empty.
func (d *deque[T]) front() *T {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.n == 0 {
		return nil
	}
	return d.at(0)
}

func (d *deque[T]) popFront() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ring[d.lo] = nil
	d.lo = (d.lo + 1) % len(d.ring)
	d.n--
}

// find returns the first element for which ok is true, nil if there is none.
// ok must be false up to some element and true from there on.
func (d *deque[T]) find(ok func(*T) bool) *T {
	d.mu.Lock()
	defer d.mu.Unlock()
	i := sort.Search(d.n, func(i int) bool { return ok(d.at(i)) })
	if i == d.n {
		return nil
	}
	return d.at(i)
}
