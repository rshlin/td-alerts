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

// record adds t and drops the oldest tick if there are limit already.
func (h *history) record(t *Tick, clock int64, limit uint64) {
	volume := math.NaN()
	if t.Flags&FlagVolume != 0 {
		if !lateVolume(t.DayVolume, h.reference) {
			h.reference = t.DayVolume
		}
		volume = h.reference
	}
	if h.tail-h.head == limit {
		h.head++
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
