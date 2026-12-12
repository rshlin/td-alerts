package domain

import (
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"td-alerts/internal/race"
)

func TestIndexMatchesNaiveScan(t *testing.T) {
	const (
		runs     = 2000
		maxSlots = 400
	)
	for seed := range uint64(runs) {
		rng := rand.New(rand.NewPCG(seed, 0))
		var (
			x      LevelIndex
			live   = map[uint32]float64{}
			issued []Entry
			slots  = rng.Perm(maxSlots)
			last   float64
			moved  bool
		)
		for range 60 {
			switch rng.IntN(5) {
			case 0:
				n := min(1+rng.IntN(3), len(slots))
				if rng.IntN(4) == 0 {
					n = rng.IntN(len(slots) + 1)
				}
				batch := make([]Entry, n)
				for i := range batch {
					level := float64(rng.IntN(11) - 5)
					if level == 0 && rng.IntN(2) == 0 {
						level = math.Copysign(0, -1)
					}
					batch[i] = Entry{Level: level, Slot: uint32(slots[i])}
					live[batch[i].Slot] = level
				}
				slots = slots[n:]
				issued = append(issued, batch...)
				x.Insert(batch)
			case 1:
				if len(issued) == 0 {
					continue
				}
				n := 1
				if rng.IntN(4) == 0 {
					n = len(issued)
				}
				for range n {
					e := issued[rng.IntN(len(issued))]
					delete(live, e.Slot)
					x.Remove(e.Slot, e.Level)
				}
			default:
				v := float64(rng.IntN(25)-12) / 2
				var want []uint32
				for slot, level := range live {
					if moved && (v >= level) != (last >= level) {
						want = append(want, slot)
					}
				}
				slices.Sort(want)

				crossed, up := x.Move(v)
				var got []uint32
				for _, slot := range crossed {
					if slot != math.MaxUint32 {
						got = append(got, slot)
					}
				}
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Fatalf("seed %d: %v to %v crossed %v, want %v", seed, last, v, got, want)
				}
				if len(want) > 0 && up != (v > last) {
					t.Fatalf("seed %d: %v to %v reported up=%v", seed, last, v, up)
				}
				if dead := len(crossed) - len(got); dead > max(len(live), minCompact) {
					t.Fatalf("seed %d: %d tombstones kept for %d live entries", seed, dead, len(live))
				}
				last, moved = v, true
			}
		}
	}
}

func TestIndexTreatsEqualityAsAbove(t *testing.T) {
	var x LevelIndex
	x.Insert([]Entry{{Level: 100, Slot: 7}})
	var got []string
	for _, v := range []float64{99, 100, 100, 99, 100} {
		crossed, up := x.Move(v)
		switch {
		case len(crossed) == 0:
			got = append(got, "-")
		case up:
			got = append(got, "up")
		default:
			got = append(got, "down")
		}
	}
	if want := []string{"-", "up", "-", "down", "up"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestIndexDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	const n = 1000
	entries := uniformEntries(n)
	var x LevelIndex
	x.Insert(slices.Clone(entries))
	x.Move(0)
	// AllocsPerRun calls the function twice; the compaction falls into the second, measured call.
	allocs := testing.AllocsPerRun(1, func() {
		for _, e := range entries[:n*2/5] {
			x.Move(e.Level)
			x.Remove(e.Slot, e.Level)
		}
		entries = entries[n*2/5:]
	})
	if allocs != 0 {
		t.Fatalf("%v allocations", allocs)
	}
}

// uniformEntries returns the levels 1..n in random order.
func uniformEntries(n int) []Entry {
	entries := make([]Entry, n)
	for i, p := range rand.New(rand.NewPCG(1, 2)).Perm(n) {
		entries[i] = Entry{Level: float64(p + 1), Slot: uint32(i)}
	}
	return entries
}

func BenchmarkMove(b *testing.B) {
	const n = 100_000
	for _, bm := range []struct {
		name string
		path [2]float64
	}{
		{"100k_quiet", [2]float64{n/2 + 0.25, n/2 + 0.75}},
		{"100k_storm", [2]float64{0, n}},
	} {
		b.Run(bm.name, func(b *testing.B) {
			var x LevelIndex
			x.Insert(uniformEntries(n))
			x.Move(bm.path[1])
			var sum, i int
			for b.Loop() {
				crossed, _ := x.Move(bm.path[i&1])
				for _, slot := range crossed {
					sum += int(slot)
				}
				i++
			}
			if bm.name == "100k_storm" && sum == 0 {
				b.Fatal("nothing crossed")
			}
		})
	}
}

func BenchmarkInsert100k(b *testing.B) {
	const n = 100_000
	entries := uniformEntries(n)
	b.Run("bulk", func(b *testing.B) {
		batch := make([]Entry, n)
		for b.Loop() {
			copy(batch, entries)
			var x LevelIndex
			x.Insert(batch)
		}
	})
	b.Run("replace_one", func(b *testing.B) {
		var x LevelIndex
		x.Insert(slices.Clone(entries))
		x.Move(n / 2)
		e := Entry{Level: 0.5, Slot: n}
		x.Insert([]Entry{e})
		for b.Loop() {
			x.Remove(e.Slot, e.Level)
			e.Slot++
			x.Insert([]Entry{e})
		}
	})
}
