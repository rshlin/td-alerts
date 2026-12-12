package domain

import (
	"cmp"
	"math"
	"slices"
)

const (
	// tombstone marks a removed entry in LevelIndex.slots.
	tombstone = math.MaxUint32
	// minCompact is the length below which Remove leaves tombstones to Insert.
	minCompact = 64
)

// Entry is a slot waiting at a finite level.
type Entry struct {
	Level float64
	Slot  uint32
}

// LevelIndex finds the slots whose side, value >= level, changes when a value
// moves. A slot may be in the index once at a time and must not be math.MaxUint32.
// The zero value is an empty index.
type LevelIndex struct {
	// Parallel arrays sorted by (level, id). slots equals ids except for
	// tombstones; ids keeps the order searchable for Remove.
	levels []float64
	slots  []uint32
	ids    []uint32

	// Once ready, pos is the number of levels <= cur.
	pos   int
	cur   float64
	ready bool
	dead  int
}

// Ready reports whether the index has a value, that is, Move has been called.
func (x *LevelIndex) Ready() bool { return x.ready }

// Value returns the value of the latest Move.
func (x *LevelIndex) Value() (v float64, ok bool) { return x.cur, x.ready }

// Insert adds entries and sorts the argument in place. If the index is ready,
// the new entries take their side from the current value.
func (x *LevelIndex) Insert(entries []Entry) {
	slices.SortFunc(entries, func(a, b Entry) int {
		return compareEntries(a.Level, a.Slot, b.Level, b.Slot)
	})
	x.compact()

	old := len(x.levels)
	size := old + len(entries)
	x.levels = slices.Grow(x.levels, len(entries))[:size]
	x.slots = slices.Grow(x.slots, len(entries))[:size]
	x.ids = slices.Grow(x.ids, len(entries))[:size]

	// Merging from the end never overwrites an entry that has not moved yet.
	for j := len(entries) - 1; j >= 0; j-- {
		e := entries[j]
		at := x.search(old, e.Level, e.Slot)
		copy(x.levels[at+j+1:], x.levels[at:old])
		copy(x.slots[at+j+1:], x.slots[at:old])
		copy(x.ids[at+j+1:], x.ids[at:old])
		x.levels[at+j], x.slots[at+j], x.ids[at+j] = e.Level, e.Slot, e.Slot
		old = at
	}
	x.seek()
}

// Remove deletes the entry inserted with this slot and level, if it is still
// there. It may move other entries, so it invalidates the result of Move.
func (x *LevelIndex) Remove(slot uint32, level float64) {
	at := x.search(len(x.levels), level, slot)
	if at == len(x.levels) || x.slots[at] != slot || x.levels[at] != level {
		return
	}
	x.slots[at] = tombstone
	x.dead++
	if len(x.slots) > minCompact && x.dead > len(x.slots)/2 {
		x.compact()
	}
}

// Move sets the current value, which must not be NaN, and returns the slots whose
// side changed, and whether they are now above. The first Move only sets the sides.
// crossed aliases the index: it is read-only, valid until the next call of Insert,
// Remove or Move, and holds math.MaxUint32 in place of removed slots.
func (x *LevelIndex) Move(v float64) (crossed []uint32, up bool) {
	x.cur = v
	if !x.ready {
		x.ready = true
		x.seek()
		return nil, false
	}
	old := x.pos
	if old < len(x.levels) && x.levels[old] <= v {
		x.pos = x.gallopUp(old, v)
		return x.slots[old:x.pos], true
	}
	if old > 0 && x.levels[old-1] > v {
		x.pos = x.gallopDown(old-1, v)
		return x.slots[x.pos:old], false
	}
	return nil, false
}

// gallopUp returns the number of levels <= v, given levels[lo] <= v.
func (x *LevelIndex) gallopUp(lo int, v float64) int {
	step := 1
	for lo+step < len(x.levels) && x.levels[lo+step] <= v {
		lo += step
		step *= 2
	}
	return x.bisect(lo, min(lo+step, len(x.levels)), v)
}

// gallopDown returns the number of levels <= v, given levels[hi] > v.
func (x *LevelIndex) gallopDown(hi int, v float64) int {
	step := 1
	for hi-step >= 0 && x.levels[hi-step] > v {
		hi -= step
		step *= 2
	}
	return x.bisect(max(hi-step, -1), hi, v)
}

// bisect returns the number of levels <= v. It requires levels[lo] <= v or
// lo == -1, and levels[hi] > v or hi == len(levels).
func (x *LevelIndex) bisect(lo, hi int, v float64) int {
	for hi-lo > 1 {
		mid := int(uint(lo+hi) >> 1)
		if x.levels[mid] <= v {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi
}

// search returns the position of the first of the leading n entries that is not
// before (level, slot), or n.
func (x *LevelIndex) search(n int, level float64, slot uint32) int {
	lo, hi := 0, n
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if compareEntries(x.levels[mid], x.ids[mid], level, slot) < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// seek restores pos after the arrays have changed.
func (x *LevelIndex) seek() {
	if x.ready {
		x.pos = x.bisect(-1, len(x.levels), x.cur)
	}
}

// compact drops the tombstones in place.
func (x *LevelIndex) compact() {
	if x.dead == 0 {
		return
	}
	n := 0
	for i, slot := range x.slots {
		if slot == tombstone {
			continue
		}
		x.levels[n], x.slots[n], x.ids[n] = x.levels[i], slot, slot
		n++
	}
	x.levels, x.slots, x.ids = x.levels[:n], x.slots[:n], x.ids[:n]
	x.dead = 0
	x.seek()
}

// compareEntries orders by level, then slot. -0 and +0 are the same level.
func compareEntries(levelA float64, slotA uint32, levelB float64, slotB uint32) int {
	if c := cmp.Compare(levelA, levelB); c != 0 {
		return c
	}
	return cmp.Compare(slotA, slotB)
}
