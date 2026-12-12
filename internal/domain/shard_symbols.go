package domain

import (
	"fmt"
	"slices"
)

const (
	slabSymbols = 256
	prefixChunk = 16 << 10 // bytes
)

// symbol is kept for every name that ever ticked, rules or not, because a series
// created later starts from its latest ticks.
type symbol struct {
	name     string
	last     Tick  // as received
	clock    int64 // max TS so far
	past     history
	series   []*series
	next     *symbol // same hash, other name
	seen     bool    // has ticked
	overflow bool    // seen too late for wildcard rules
}

// series is one series of one symbol with the slots that watch it.
type series struct {
	spec    SeriesSpec
	sym     *symbol
	values  Series
	index   LevelIndex
	users   int     // slots of live rules, finished ones included
	pending []Entry // placed but not yet in the index
}

func (s *Shard) lookup(hash uint64, name []byte) *symbol {
	sym := s.symbols[hash]
	for sym != nil && sym.name != string(name) {
		sym = sym.next
	}
	return sym
}

// intern adds a symbol that lookup did not find.
func (s *Shard) intern(hash uint64, name string) *symbol {
	if len(s.slab) == cap(s.slab) {
		s.slab = make([]symbol, 0, slabSymbols)
	}
	s.slab = append(s.slab, symbol{name: name, next: s.symbols[hash]})
	sym := &s.slab[len(s.slab)-1]
	s.symbols[hash] = sym
	return sym
}

// see prepares sym for its first tick, whose event time is ts.
func (s *Shard) see(sym *symbol, ts int64) {
	s.stats.Symbols++
	if len(s.ranked) >= s.cfg.MaxSymbols {
		sym.overflow = true
	} else {
		s.ranked = append(s.ranked, sym)
		for _, live := range s.wildcards {
			s.place(live, len(live.slots), sym)
		}
		s.insertPlaced()
	}
	sym.seen = true
	sym.clock = ts
}

// seriesOf returns the running series of sym with this spec or starts one.
func (s *Shard) seriesOf(sym *symbol, spec SeriesSpec) *series {
	for _, ser := range sym.series {
		if ser.spec == spec {
			return ser
		}
	}
	values, err := NewSeries(spec)
	if err != nil {
		panic(fmt.Sprintf("domain: add accepted a rule without a series: %v", err))
	}
	ser := &series{spec: spec, sym: sym, values: values}
	sym.series = append(sym.series, ser)
	if sym.seen {
		ser.replay()
	}
	return ser
}

// replay feeds a new series the retained ticks of its symbol.
func (ser *series) replay() {
	var t Tick
	update := func() {
		if v, ok := ser.values.Update(&t); ok {
			ser.index.Move(v)
		}
	}
	if ser.spec.Kind != KindLast {
		past := &ser.sym.past
		for pos := past.head; pos != past.tail; pos++ {
			t = past.tick(pos)
			update()
		}
	}
	t = ser.sym.last
	t.TS = ser.sym.clock
	update()
}

// release ends series that no live rule uses any more.
func (s *Shard) release() {
	for _, ser := range s.released {
		ser.users--
		if ser.users == 0 {
			at := slices.Index(ser.sym.series, ser)
			ser.sym.series = slices.Delete(ser.sym.series, at, at+1)
		}
	}
	clear(s.released)
	s.released = s.released[:0]
}

// buildPrefix renders the constant part of the slot's payloads. Prefixes share
// chunks; the GC frees a chunk when its last slot is updated or deleted.
func (s *Shard) buildPrefix(sl *slot) {
	s.scratch = s.cfg.Renderer.RulePrefix(s.scratch[:0], sl.rule, sl.series.sym.name)
	if cap(s.prefixes)-len(s.prefixes) < len(s.scratch) {
		s.prefixes = make([]byte, 0, max(prefixChunk, len(s.scratch)))
	}
	off := len(s.prefixes)
	s.prefixes = append(s.prefixes, s.scratch...)
	sl.prefix = s.prefixes[off:len(s.prefixes):len(s.prefixes)]
}
