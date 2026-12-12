// Package domain holds the alert engine's types and rule evaluation. It performs
// no I/O. docs/semantics.md defines what the evaluation must produce.
package domain

import (
	"encoding/binary"
	"math/bits"
)

// Tick.Flags. The first three say which optional fields the feed sent.
const (
	FlagBid uint8 = 1 << iota
	FlagAsk
	FlagVolume
	FlagForeign // forwarded from the symbol's home shard; feeds pair rules only
)

// Tick is one price update. It holds no pointers, so the GC never scans a batch.
type Tick struct {
	SymHash                    uint64
	Sym                        [16]byte // zero when SymLen > 16: the name is in Batch.Long
	TS                         int64    // event time, ns
	Price, Bid, Ask, DayVolume float64
	Recv                       int64  // local receive time, ns
	N                          uint64 // per-symbol tick number from the feed, 0 when absent
	LongOff                    uint32
	SymLen                     uint16
	Flags                      uint8
}

// Batch has one owner at a time; passing it on passes ownership.
type Batch struct {
	Ticks []Tick
	Long  []byte // full names of symbols longer than 16 bytes
}

// SetSymbol stores the ASCII upper-cased sym as t's symbol. t must belong to b,
// and sym must not exceed math.MaxUint16 bytes.
func (b *Batch) SetSymbol(t *Tick, sym []byte) {
	t.Sym = [16]byte{}
	t.SymLen = uint16(len(sym))
	t.LongOff = 0
	var name []byte
	if len(sym) <= len(t.Sym) {
		name = t.Sym[:len(sym)]
		copy(name, sym)
	} else {
		t.LongOff = uint32(len(b.Long))
		b.Long = append(b.Long, sym...)
		name = b.Long[t.LongOff:]
	}
	for i, c := range name {
		if 'a' <= c && c <= 'z' {
			name[i] = c - ('a' - 'A')
		}
	}
	t.SymHash = HashSymbol(name)
}

// Symbol returns the name of t, which must belong to b. The result aliases t or b.
func (b *Batch) Symbol(t *Tick) []byte {
	if int(t.SymLen) <= len(t.Sym) {
		return t.Sym[:t.SymLen]
	}
	return b.Long[t.LongOff : t.LongOff+uint32(t.SymLen)]
}

// CopyTick appends src.Ticks[i] to b together with its long name, if it has one.
func (b *Batch) CopyTick(src *Batch, i int) {
	b.Ticks = append(b.Ticks, src.Ticks[i])
	t := &b.Ticks[len(b.Ticks)-1]
	if int(t.SymLen) > len(t.Sym) {
		name := src.Symbol(t)
		t.LongOff = uint32(len(b.Long))
		b.Long = append(b.Long, name...)
	}
}

// Reset empties b and keeps its memory.
func (b *Batch) Reset() {
	b.Ticks = b.Ticks[:0]
	b.Long = b.Long[:0]
}

// BatchPool is a fixed set of batches. Get blocks while all of them are in use,
// so the pool must hold more batches than can be in flight at once.
type BatchPool struct{ free chan *Batch }

// longBytes is the room for long names per tick of a batch. It fits a batch full of
// option symbols (21 bytes); only a batch full of longer names still has to grow.
const longBytes = 32

// NewBatch allocates a batch with room for ticks ticks and their long names.
func NewBatch(ticks int) *Batch {
	return &Batch{Ticks: make([]Tick, 0, ticks), Long: make([]byte, 0, ticks*longBytes)}
}

// NewBatchPool allocates size batches with room for ticks ticks each.
func NewBatchPool(size, ticks int) *BatchPool {
	p := &BatchPool{free: make(chan *Batch, size)}
	for range size {
		p.free <- NewBatch(ticks)
	}
	return p
}

// Get returns an empty batch.
func (p *BatchPool) Get() *Batch { return <-p.free }

// Put returns a batch obtained from Get.
func (p *BatchPool) Put(b *Batch) {
	b.Reset()
	p.free <- b
}

// wyhash constants. The hash is fixed, not seeded per process, so that
// SHARD_BY=hash places the symbols equally in every run. With first_seen that also needs
// the same order of arrival.
const (
	hashK0 = 0xa0761d6478bd642f
	hashK1 = 0xe7037ed1a0b428db
)

// HashSymbol hashes a full upper-case symbol name. Different names may collide:
// compare names as well before treating two symbols as the same.
func HashSymbol(upper []byte) uint64 {
	n := len(upper)
	h := uint64(hashK0)
	var a, b uint64
	switch {
	case n > 16:
		for p := upper; len(p) > 16; p = p[16:] {
			h = hashMix(binary.LittleEndian.Uint64(p)^hashK1, binary.LittleEndian.Uint64(p[8:])^h)
		}
		a = binary.LittleEndian.Uint64(upper[n-16:])
		b = binary.LittleEndian.Uint64(upper[n-8:])
	case n >= 8:
		a = binary.LittleEndian.Uint64(upper)
		b = binary.LittleEndian.Uint64(upper[n-8:])
	case n >= 4:
		a = uint64(binary.LittleEndian.Uint32(upper))
		b = uint64(binary.LittleEndian.Uint32(upper[n-4:]))
	case n > 0:
		a = uint64(upper[0])<<16 | uint64(upper[n>>1])<<8 | uint64(upper[n-1])
	}
	return hashMix(hashK1^uint64(n), hashMix(a^hashK1, b^h))
}

func hashMix(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}
