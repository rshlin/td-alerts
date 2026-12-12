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
	pairs    []*series // of pair rules on this symbol
	pairedBy []*series // of pair rules on others that have this one as the other symbol
	next     *symbol   // same hash, other name
	seen     bool      // has ticked
	foreign  bool      // gets foreign ticks and only serves pairs of other symbols
	overflow bool      // seen too late for wildcard rules
}

// series is one series of one symbol with the slots that watch it.
type series struct {
	spec    SeriesSpec
	pair    *pairSeries // nil: the values come from values
	sym     *symbol
	values  Series
	index   LevelIndex
	users   int     // slots of live rules, finished ones included, their conditions and pairs
	pending []Entry // placed but not yet in the index
}

// clock is the event time for the cooldowns of the slots.
func (ser *series) clock() int64 {
	if ser.pair != nil {
		return max(ser.sym.clock, ser.pair.other.sym.clock)
	}
	return ser.sym.clock
}

// acknowledge enters the latest N of the symbols in ack.
func (ser *series) acknowledge(ack *RuleAck) {
	ack.N = ser.sym.last.N
	if ser.pair != nil {
		ack.OtherN, ack.HasOther = ser.pair.other.sym.last.N, true
	}
}

// isPrice reports whether the values are the prices of the ticks.
func (ser *series) isPrice() bool { return ser.spec.Kind == KindLast && ser.pair == nil }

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
	if !sym.foreign {
		s.rank(sym)
	}
	sym.seen = true
	sym.clock = ts
}

// rank lets the wildcard rules see sym if it is among the first MaxSymbols and there are
// slots left. A rule that was refused a slot gets none for later symbols either, see
// liveRule.slots.
func (s *Shard) rank(sym *symbol) {
	s.stats.Symbols++
	if len(s.ranked) >= s.cfg.MaxSymbols {
		sym.overflow = true
		return
	}
	s.ranked = append(s.ranked, sym)
	for _, live := range s.wildcards {
		if len(live.slots) < len(s.ranked)-1 || s.wildcardSlots >= s.cfg.MaxWildcardSlots {
			s.stats.WildcardRefused++
			continue
		}
		s.place(live, len(live.slots), sym)
	}
	s.insertPlaced()
}

// find returns the running series with this spec, nil if there is none.
func (sym *symbol) find(spec SeriesSpec) *series {
	for _, ser := range sym.series {
		if ser.spec == spec {
			return ser
		}
	}
	return nil
}

// seriesOf returns the running series of sym with this spec or starts one.
func (s *Shard) seriesOf(sym *symbol, spec SeriesSpec) *series {
	if ser := sym.find(spec); ser != nil {
		return ser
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
	for i := 0; i < len(s.released); i++ { // the end of a pair releases its operands
		ser := s.released[i]
		ser.users--
		if ser.users > 0 {
			continue
		}
		if p := ser.pair; p != nil {
			unlist(&ser.sym.pairs, ser)
			if other := p.other.sym; other != ser.sym {
				unlist(&other.pairedBy, ser)
			}
			s.released = append(s.released, p.primary, p.other)
			continue
		}
		unlist(&ser.sym.series, ser)
		if ser.sym.foreign && len(ser.sym.series) == 0 {
			// Its ticks stop coming: the latest one must not outlive them.
			ser.sym.seen, ser.sym.last = false, Tick{}
		}
	}
	clear(s.released)
	s.released = s.released[:0]
}

func unlist(from *[]*series, ser *series) {
	at := slices.Index(*from, ser)
	*from = slices.Delete(*from, at, at+1)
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
