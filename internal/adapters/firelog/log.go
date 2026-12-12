// Package firelog keeps all firings in memory as ready SSE frames. One goroutine
// appends; any number of cursors read without holding it up.
package firelog

import (
	"sort"
	"strconv"
	"sync"
	"sync/atomic"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

const (
	defaultChunkBytes = 4 << 20
	// minFrameBytes sizes the per-frame arrays of a chunk. Shorter frames are
	// allowed: the chunk then ends before its bytes are used up.
	minFrameBytes = 128
	// maxFrameHead is the length of "id: <seq>\ndata: " for the longest seq.
	maxFrameHead = len("id: ") + 20 + len("\ndata: ")
	// indexChunkLen makes an indexChunk exactly 4 KiB.
	indexChunkLen = 511
)

// Config sizes a Log.
type Config struct {
	ChunkBytes int // 0 = 4 MiB
}

// Log implements ports.Journal.
//
// Append publishes in this order: frame, owner index, head. A reader loads the
// head first and never looks at anything past it, so it needs no lock.
type Log struct {
	chunkBytes int

	mu     sync.Mutex
	byName map[string]uint32
	owners spine[owner] // written under mu
	all    cursorSet    // cursors of all owners

	_      [128]byte
	head   atomic.Uint64 // seq of the latest firing, the first one is 1
	chunks spine[chunk]
	_      [128]byte

	// The rest belongs to the goroutine that calls Append.
	tail       *chunk
	used       int // bytes of tail
	frames     int // frames in tail
	suffix     []byte
	touched    []*owner      // owners with a firing in the current batch
	fireNo     [][]uint64    // last FireNo by shard and slot
	violations atomic.Uint64 // read by anyone
}

var _ ports.Journal = (*Log)(nil)

// New returns an empty log.
func New(cfg Config) *Log {
	if cfg.ChunkBytes <= 0 {
		cfg.ChunkBytes = defaultChunkBytes
	}
	return &Log{chunkBytes: cfg.ChunkBytes, byName: map[string]uint32{}}
}

// Head returns the seq of the latest firing, 0 if there was none.
func (l *Log) Head() uint64 { return l.head.Load() }

// Violations counts firings whose FireNo did not follow the previous one of
// their slot. They are delivered all the same.
func (l *Log) Violations() uint64 { return l.violations.Load() }

// Owner implements ports.Journal.
func (l *Log) Owner(name string) uint32 {
	l.mu.Lock()
	defer l.mu.Unlock()
	idx, ok := l.byName[name]
	if !ok {
		idx = uint32(len(l.owners.load()))
		l.byName[name] = idx
		o := &owner{}
		o.committed.Store(l.head.Load())
		l.owners.push(o)
	}
	return idx
}

// Append implements ports.Journal.
func (l *Log) Append(b *domain.FiringBatch, emitNS int64) {
	l.suffix = append(l.suffix[:0], `,"emit_ns":`...)
	l.suffix = strconv.AppendInt(l.suffix, emitNS, 10)
	l.suffix = append(l.suffix, "}\n\n"...)

	owners := l.owners.load()
	seq := l.head.Load()
	for i := range b.Metas {
		m := &b.Metas[i]
		seq++
		l.checkFireNo(b.Shard, m)
		l.store(seq, m.Recv, b.Payload[m.Off:m.Off+m.Len])
		o := owners[m.Owner]
		o.index.add(seq)
		if !o.touched {
			o.touched = true
			l.touched = append(l.touched, o)
		}
	}
	l.head.Store(seq)

	for _, o := range l.touched {
		o.touched = false
		o.cursors.wake()
	}
	l.touched = l.touched[:0]
	l.all.wake()
}

func (l *Log) checkFireNo(shard int, m *domain.FiringMeta) {
	for shard >= len(l.fireNo) {
		l.fireNo = append(l.fireNo, nil)
	}
	slots := l.fireNo[shard]
	if n := int(m.Slot) + 1; n > len(slots) {
		slots = append(slots, make([]uint64, n-len(slots))...)
		l.fireNo[shard] = slots
	}
	if m.FireNo != slots[m.Slot]+1 {
		l.violations.Add(1)
	}
	slots[m.Slot] = m.FireNo
}

func (l *Log) store(seq uint64, recv int64, payload []byte) {
	need := maxFrameHead + len(payload) + len(l.suffix)
	if l.tail == nil || l.used+need > len(l.tail.data) || l.frames == len(l.tail.ends) {
		l.tail = newChunk(seq, max(l.chunkBytes, need))
		l.used, l.frames = 0, 0
		l.chunks.push(l.tail)
	}
	f := l.tail.data[:l.used]
	f = append(f, "id: "...)
	f = strconv.AppendUint(f, seq, 10)
	f = append(f, "\ndata: "...)
	f = append(f, payload...)
	f = append(f, l.suffix...)
	l.used = len(f)
	l.tail.ends[l.frames] = uint32(l.used)
	l.tail.recv[l.frames] = recv
	l.frames++
}

// chunk holds consecutive frames. Its slices never grow, and what belongs to a
// published seq never changes.
type chunk struct {
	first uint64   // seq of frame 0
	ends  []uint32 // end of each frame in data
	recv  []int64
	data  []byte
}

func newChunk(first uint64, size int) *chunk {
	frames := size/minFrameBytes + 1
	return &chunk{
		first: first,
		ends:  make([]uint32, frames),
		recv:  make([]int64, frames),
		data:  make([]byte, size),
	}
}

func (c *chunk) frame(seq uint64) (frame []byte, recv int64) {
	i := seq - c.first
	start := uint32(0)
	if i > 0 {
		start = c.ends[i-1]
	}
	return c.data[start:c.ends[i]], c.recv[i]
}

// owner is the state of one interned owner.
type owner struct {
	committed atomic.Uint64 // the highest position its cursors have committed
	cursors   cursorSet
	_         [128]byte
	index     index
	touched   bool // belongs to Append
}

func (o *owner) commit(seq uint64) {
	for {
		old := o.committed.Load()
		if old >= seq || o.committed.CompareAndSwap(old, seq) {
			return
		}
	}
}

// index lists the seqs of one owner in ascending order.
type index struct {
	chunks spine[indexChunk]
}

type indexChunk struct {
	n    atomic.Uint64 // published length, never 0 once the chunk is in a spine
	seqs [indexChunkLen]uint64
}

func (x *index) add(seq uint64) {
	chunks := x.chunks.load()
	if len(chunks) > 0 {
		last := chunks[len(chunks)-1]
		if n := last.n.Load(); n < indexChunkLen {
			last.seqs[n] = seq
			last.n.Store(n + 1)
			return
		}
	}
	c := &indexChunk{}
	c.seqs[0] = seq
	c.n.Store(1)
	x.chunks.push(c)
}

// after returns the seqs that follow seq, up to the end of an index chunk. It
// is empty only if there are none.
func (x *index) after(seq uint64) []uint64 {
	chunks := x.chunks.load()
	i := sort.Search(len(chunks), func(i int) bool {
		c := chunks[i]
		return c.seqs[c.n.Load()-1] > seq
	})
	if i == len(chunks) {
		return nil
	}
	seqs := chunks[i].seqs[:chunks[i].n.Load()]
	return seqs[sort.Search(len(seqs), func(i int) bool { return seqs[i] > seq }):]
}

// spine is an append-only list with one writer at a time. Readers work on the
// snapshot they loaded: push writes only past its end.
type spine[T any] struct {
	list atomic.Pointer[[]*T]
}

func (s *spine[T]) load() []*T {
	if p := s.list.Load(); p != nil {
		return *p
	}
	return nil
}

func (s *spine[T]) push(v *T) {
	list := append(s.load(), v)
	s.list.Store(&list)
}
