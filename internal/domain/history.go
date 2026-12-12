package domain

import "math"

// pastTick is what a series may read of a replayed tick.
type pastTick struct {
	clock  int64 // symbol clock
	price  float64
	volume float64 // reference day volume after the tick, NaN if it had no volume
}

// history holds the latest ticks of a symbol before its last one, which the symbol
// keeps itself: a symbol that ticked once has no ring. It stores the reference of
// day_volume in place of the raw value. Replayed, both give the same volume_sum, but
// a raw late tick would be a wrong reference once the ticks before it are gone.
type history struct {
	ring[pastTick]
	reference float64
}

// historyBudget limits the rings of a shard together.
type historyBudget struct {
	left   int // ticks by which rings may still grow
	capped int // rings that were refused growth
}

// record adds t and drops the oldest tick if there are limit already or the ring is
// full and may not grow.
func (h *history) record(t *Tick, clock int64, limit uint64, budget *historyBudget) {
	volume := math.NaN()
	if t.Flags&FlagVolume != 0 {
		if !lateVolume(t.DayVolume, h.reference) {
			h.reference = t.DayVolume
		}
		volume = h.reference
	}
	switch h.tail - h.head {
	case limit:
		h.head++
	case uint64(len(h.buf)):
		if growth := h.growth(); growth <= budget.left {
			budget.left -= growth
			break
		}
		if h.head == 0 { // the first refusal: below the limit nothing else moves head
			budget.capped++
		}
		h.head++
		if len(h.buf) == 0 {
			h.tail++
			return
		}
	}
	h.push(pastTick{clock, t.Price, volume})
}

// tick returns the tick at pos as a series expects it.
func (h *history) tick(pos uint64) Tick {
	p := h.at(pos)
	t := Tick{TS: p.clock, Price: p.price}
	if !math.IsNaN(p.volume) {
		t.DayVolume, t.Flags = p.volume, FlagVolume
	}
	return t
}
