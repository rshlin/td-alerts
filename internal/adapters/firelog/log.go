// Package firelog keeps the latest firings in memory as ready SSE frames. One
// goroutine appends; any number of cursors read. docs/semantics.md, section
// Delivery, says what a cursor may miss.
package firelog

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

const (
	defaultChunkBytes    = 4 << 20
	defaultLogBytes      = 4 << 30
	defaultGrace         = 30 * time.Second
	defaultWriteDeadline = 5 * time.Second
	// maxFrameHead is the length of "id: <seq>\ndata: " for the longest seq.
	maxFrameHead = len("id: ") + 20 + len("\ndata: ")
)

// ErrClosed is returned by the cursors of a closed Log.
var ErrClosed = errors.New("firelog: closed")

// Config sizes a Log. The zero value of a field stands for its default.
type Config struct {
	ChunkBytes int // 4 MiB, or an eighth of LogBytes if that is less
	// LogBytes limits everything that grows with the number of firings: frames,
	// per-frame arrays and owner index entries, free and prepared chunks included.
	// The chunk being filled is kept whatever the limit. 4 GiB.
	LogBytes int64
	// Grace is how long a disconnected owner counts as a holder of the log. 30 s.
	Grace time.Duration
	// WriteDeadline is how long a cursor may take to commit, or to ask for more,
	// before Append stops waiting for it. 5 s.
	WriteDeadline time.Duration
	Clock         Clock // the system clock
}

// Clock tells the time and calls f once at the given time, at once if that has
// passed. stop reports whether it prevented the call.
type Clock interface {
	Now() time.Time
	At(t time.Time, f func()) (stop func() bool)
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }

func (systemClock) At(t time.Time, f func()) func() bool {
	return time.AfterFunc(time.Until(t), f).Stop
}

// Log implements ports.Journal.
//
// Append publishes in this order: frame, owner index, head. A reader loads the
// head first. It may see index entries past that head and must ignore them.
//
// Eviction (see evict) and readers meet in cursor.mu. Lock order: Log.mu,
// cursor.mu, then the mutex of a deque or cursorSet.
type Log struct {
	cfg  Config
	done chan struct{} // closed by Close
	once sync.Once

	mu     sync.Mutex
	byName map[string]uint32
	open   map[*cursor]struct{}
	owners atomic.Pointer[[]*owner] // append-only, written under mu

	all     cursorSet     // cursors of all owners
	moved   chan struct{} // capacity 1: a cursor changed while Append may be waiting
	evicted atomic.Uint64 // the latest evicted seq; written under mu
	resyncs atomic.Uint64

	_      [128]byte
	head   atomic.Uint64 // seq of the latest firing, the first one is 1
	chunks deque[chunk]
	_      [128]byte

	memory     atomic.Int64 // what LogBytes limits; written by Append
	blockedNs  atomic.Int64
	violations atomic.Uint64
	dropped    atomic.Uint64

	// The rest belongs to the goroutine that calls Append.
	tail        *chunk // nil = the next firing starts a chunk
	used        int    // bytes of tail
	frames      int    // frames in tail
	free        []*chunk
	freeIndex   []*indexChunk
	indexChunks int         // free ones included
	prepared    chan *chunk // capacity 1
	preparing   bool        // prepared has a chunk or will get one
	suffix      []byte
	touched     []*owner   // owners with a firing that is not published yet
	fireNo      [][]uint64 // last FireNo by shard and slot
	stalled     []*cursor  // scratch space of evict
	losers      []*owner   // the same
}

var _ ports.Journal = (*Log)(nil)

// New returns an empty log.
func New(cfg Config) *Log {
	if cfg.LogBytes <= 0 {
		cfg.LogBytes = defaultLogBytes
	}
	if cfg.ChunkBytes <= 0 {
		cfg.ChunkBytes = int(min(defaultChunkBytes, cfg.LogBytes/8))
	}
	if cfg.Grace <= 0 {
		cfg.Grace = defaultGrace
	}
	if cfg.WriteDeadline <= 0 {
		cfg.WriteDeadline = defaultWriteDeadline
	}
	if cfg.Clock == nil {
		cfg.Clock = systemClock{}
	}
	l := &Log{
		cfg:      cfg,
		done:     make(chan struct{}),
		byName:   map[string]uint32{},
		open:     map[*cursor]struct{}{},
		moved:    make(chan struct{}, 1),
		prepared: make(chan *chunk, 1),
	}
	l.owners.Store(new([]*owner))
	l.prepare()
	return l
}

// Head returns the seq of the latest firing, 0 if there was none.
func (l *Log) Head() uint64 { return l.head.Load() }

// Violations counts firings whose FireNo did not follow the previous one of
// their slot. They are delivered all the same.
func (l *Log) Violations() uint64 { return l.violations.Load() }

// Stats implements ports.Journal.
func (l *Log) Stats() ports.JournalStats {
	s := ports.JournalStats{
		FireNoErrors: l.violations.Load(),
		LogBytes:     l.memory.Load(),
		Evicted:      l.evicted.Load(),
		Dropped:      l.dropped.Load(),
		Resyncs:      l.resyncs.Load(),
		BlockedNs:    l.blockedNs.Load(),
	}
	s.Head = l.head.Load() // after Evicted, so it is not below it
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.cfg.Clock.Now()
	inGrace := func(since time.Time) bool { return !now.Before(since) && now.Sub(since) < l.cfg.Grace }
	for _, o := range *l.owners.Load() {
		if o.open == 0 && inGrace(o.idleSince) {
			s.GraceHolders++
		}
	}
	for c := range l.open {
		if !c.lossy && inGrace(c.liveUntil(now)) {
			s.GraceHolders++
		}
	}
	return s
}

// Close makes Append return, also one that is waiting for a cursor, and drops
// the firings not stored yet, counted in Stats. Cursors deliver what the log
// holds, then their Next returns ErrClosed.
func (l *Log) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *Log) closed() bool {
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

// Owner implements ports.Journal.
func (l *Log) Owner(name string) uint32 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.owner(name)
}

// owner needs mu.
func (l *Log) owner(name string) uint32 {
	idx, ok := l.byName[name]
	if !ok {
		owners := *l.owners.Load()
		idx = uint32(len(owners))
		l.byName[name] = idx
		o := &owner{idleSince: l.cfg.Clock.Now()}
		o.committed.Store(l.head.Load())
		owners = append(owners, o)
		l.owners.Store(&owners)
	}
	return idx
}

// Append implements ports.Journal.
func (l *Log) Append(b *domain.FiringBatch, emitNS int64) {
	if l.closed() {
		l.dropped.Add(uint64(len(b.Metas)))
		return
	}
	l.suffix = append(l.suffix[:0], `,"emit_ns":`...)
	l.suffix = strconv.AppendInt(l.suffix, emitNS, 10)
	l.suffix = append(l.suffix, "}\n\n"...)

	owners := *l.owners.Load()
	seq := l.head.Load()
	for i := range b.Metas {
		m := &b.Metas[i]
		o := owners[m.Owner]
		size := maxFrameHead + int(m.Len) + len(l.suffix)
		if l.tail != nil && (l.used+size > len(l.tail.data) || l.frames == len(l.tail.ends)) {
			l.tail.end.Store(seq + 1)
			l.tail = nil
		}
		if (l.tail == nil || o.index.full()) && !l.makeRoom(seq, size, o) {
			l.dropped.Add(uint64(len(b.Metas) - i))
			return
		}
		seq++
		if l.tail == nil {
			l.addChunk(seq, size)
		}
		l.checkFireNo(b.Shard, m)
		l.store(seq, m, b.Payload[m.Off:m.Off+m.Len])
		if o.index.full() {
			o.index.addChunk(l.newIndexChunk(), seq)
		} else {
			o.index.add(seq)
		}
		if !o.touched {
			o.touched = true
			l.touched = append(l.touched, o)
		}
	}
	l.publish(seq)
	l.prepare() // not earlier: it would take the room made for this batch
}

// publish makes the firings up to seq visible and wakes their readers.
func (l *Log) publish(seq uint64) {
	if seq == l.head.Load() {
		return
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

func (l *Log) store(seq uint64, m *domain.FiringMeta, payload []byte) {
	f := l.tail.data[:l.used]
	f = append(f, "id: "...)
	f = strconv.AppendUint(f, seq, 10)
	f = append(f, "\ndata: "...)
	f = append(f, payload...)
	f = append(f, l.suffix...)
	l.used = len(f)
	l.tail.ends[l.frames] = uint32(l.used)
	l.tail.recv[l.frames] = m.Recv
	l.tail.owner[l.frames] = m.Owner
	l.frames++
}

// owner is the state of one interned owner.
type owner struct {
	committed atomic.Uint64 // the highest position its cursors have committed
	lost      atomic.Uint64 // the latest evicted seq of this owner; written under Log.mu
	_         [128]byte
	cursors   cursorSet
	open      int       // cursors, under Log.mu
	idleSince time.Time // when open became 0, under Log.mu
	_         [128]byte
	index     index
	touched   bool // belongs to Append
	_         [128]byte
}

func (o *owner) commit(seq uint64) {
	for {
		old := o.committed.Load()
		if old >= seq || o.committed.CompareAndSwap(old, seq) {
			return
		}
	}
}
