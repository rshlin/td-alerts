package domain

import "math"

type ShardConfig struct {
	ID         int
	Shards     int // a wildcard command goes to all of them; a shard does not check routing
	MaxSymbols int // number of symbols for which wildcard rules get slots
	// MaxWildcardSlots limits the slots of all wildcard rules together, 0 = no limit:
	// rule 12 in docs/semantics.md.
	MaxWildcardSlots int
	FiringCap        int // firings per emitted batch
	// HistoryTicks is the number of latest ticks retained per symbol for the series
	// of later rules. The latest one always is.
	HistoryTicks int
	// HistoryBudget is the number of ticks for which all symbols together get memory
	// besides their latest one, 0 = no limit. Once it is used up, a symbol retains no
	// more ticks than it already has room for.
	HistoryBudget int
	// DropStale and DropDuplicates skip the ticks that ShardStats counts as Stale and
	// as Duplicates: rule 2 in docs/semantics.md.
	DropStale, DropDuplicates bool
	// MaxTimeJump skips the ticks that ShardStats counts as TimeOutliers, 0 = off: rule 3
	// in docs/semantics.md.
	MaxTimeJump int64 // ns
	Renderer    Renderer
}

type ShardStats struct {
	Ticks            uint64 // without foreign ones, with those that a policy dropped
	Foreign          uint64 // ticks with FlagForeign: in no other counter
	Stale            uint64 // ticks with a TS below the symbol clock
	Duplicates       uint64 // ticks with the content of the symbol's previous one
	TimeOutliers     uint64 // ticks with a TS too far ahead of the symbol clock and of Recv
	Firings          uint64
	WildcardOverflow uint64 // ticks that live wildcard rules skipped because of MaxSymbols
	WildcardRefused  uint64 // slots that wildcard rules did not get because of MaxWildcardSlots
	Symbols          int    // seen so far
	Slots            int    // of live rules
	HistoryCapped    int    // symbols that retain fewer ticks because of HistoryBudget
}

// Shard evaluates the rules of its symbols. It belongs to one goroutine, so it
// has no locks, and it never reads a clock.
type Shard struct {
	cfg   ShardConfig
	sink  FiringSink
	out   *FiringBatch
	stats ShardStats

	symbols map[uint64]*symbol // by SymHash; collisions are chained
	slab    []symbol           // the unused capacity holds the next symbols
	// ranked holds the symbols wildcard rules see, the first MaxSymbols that ticked.
	ranked        []*symbol
	historyBudget historyBudget

	rules     map[string]*liveRule
	wildcards []*liveRule
	slots     slotTable
	// wildcardSlots is the number of slots of live wildcard rules.
	wildcardSlots int

	// touched and released are work lists of one command or one new symbol.
	touched  []*series
	released []*series

	// finished collects `once` slots while a result of LevelIndex.Move is in use.
	finished []uint32
	// deferred holds conditional slots until all series have the latest tick.
	deferred []deferredOffer
	clocked  Tick   // a late tick with TS set to the symbol clock
	tail     []byte // TickTail of the current event, empty until its first firing
	scratch  []byte
	prefixes []byte // the unused capacity holds the next prefixes
}

// NewShard returns a shard that fills first and hands full batches to sink.
func NewShard(cfg ShardConfig, sink FiringSink, first *FiringBatch) *Shard {
	first.Shard = cfg.ID
	budget := cfg.HistoryBudget
	if budget == 0 {
		budget = math.MaxInt
	}
	if cfg.MaxWildcardSlots == 0 {
		cfg.MaxWildcardSlots = math.MaxInt
	}
	if cfg.MaxTimeJump == 0 {
		cfg.MaxTimeJump = math.MaxInt64
	}
	return &Shard{
		cfg:           cfg,
		sink:          sink,
		out:           first,
		symbols:       map[uint64]*symbol{},
		historyBudget: historyBudget{left: budget},
		rules:         map[string]*liveRule{},
	}
}

// slot is the state of one (rule, symbol) pair. It fills one cache line, with what
// a firing needs copied from the rule.
type slot struct {
	rule   *Rule
	series *series // where the slot is indexed
	fireNo uint64  // of the latest firing; survives updates
	until  int64   // silent while the symbol clock is below it
	prefix []byte  // nil until needed
	owner  uint32
	mode   Mode
	rearm  Rearm
	// conditional says that rule.All is not empty.
	conditional bool
}

const slotChunk = 4096

// slotTable is an array of slots that grows without moving them: doubling a flat
// one would stall the shard while a flood of new symbols meets wildcard rules.
// Slots are not reused, but a chunk goes when all slotChunk of them are removed.
type slotTable struct {
	chunks  []*[slotChunk]slot
	removed []uint32 // per chunk
	n       uint32
}

func (t *slotTable) at(id uint32) *slot { return &t.chunks[id/slotChunk][id%slotChunk] }

func (t *slotTable) add() (id uint32) {
	if t.n%slotChunk == 0 {
		t.chunks = append(t.chunks, new([slotChunk]slot))
		t.removed = append(t.removed, 0)
	}
	t.n++
	return t.n - 1
}

// remove must be called once per slot; at(id) is invalid afterwards.
func (t *slotTable) remove(id uint32) {
	*t.at(id) = slot{}
	chunk := id / slotChunk
	t.removed[chunk]++
	if t.removed[chunk] == slotChunk {
		t.chunks[chunk] = nil
	}
}

// event is the value change a firing comes from.
type event struct {
	tick     *Tick
	by       string // the symbol of tick if it is the other one of a pair, else ""
	now      int64  // symbol clock
	recv     int64  // FiringMeta.Recv
	value    float64
	hasValue bool
	up       bool
	baseline bool
	partial  bool // some series of the symbol may not have the tick yet
}

type deferredOffer struct {
	slot uint32
	event
}

// fires says whether m selects a value on the given side: a change to that side,
// or the first value of a slot.
func (m Mode) fires(up, baseline bool) bool {
	switch m {
	case CrossAny:
		return !baseline
	case CrossUp:
		return up && !baseline
	case CrossDown:
		return !up && !baseline
	case IsAbove:
		return up
	case IsBelow:
		return !up
	}
	return false
}

// Known reports whether rules can have the mode: it has a name and a case in fires.
func (m Mode) Known() bool {
	return ModeNames.Of(m) != "" &&
		(m.fires(true, true) || m.fires(true, false) || m.fires(false, true) || m.fires(false, false))
}

// Apply evaluates the ticks of b in order. It does not retain b. Firings may stay
// in a partial batch until Flush.
func (s *Shard) Apply(b *Batch) {
	for i := range b.Ticks {
		t := &b.Ticks[i]
		sym := s.lookup(t.SymHash, b.Symbol(t))
		if t.Flags&FlagForeign != 0 {
			s.stats.Foreign++
			if sym == nil || len(sym.series) == 0 {
				continue // no pair needs it now, and a later one starts afresh
			}
			sym.foreign = true
		} else {
			s.stats.Ticks++
			if sym == nil {
				sym = s.intern(t.SymHash, string(b.Symbol(t)))
			}
		}
		if !sym.seen {
			s.see(sym, t.TS)
		} else {
			if t.TS <= sym.clock {
				if s.drops(sym, t) {
					continue
				}
			} else if ahead(t.TS, sym.clock) > uint64(s.cfg.MaxTimeJump) && s.outlier(sym, t) {
				continue
			}
			if s.cfg.HistoryTicks > 1 && !sym.foreign {
				sym.past.record(&sym.last, sym.clock, uint64(s.cfg.HistoryTicks-1), &s.historyBudget)
			}
		}
		sym.last = *t
		sym.clock = max(sym.clock, t.TS)
		if sym.overflow && len(s.wildcards) > 0 {
			s.stats.WildcardOverflow++
		}
		if len(sym.series) > 0 {
			s.evaluate(sym)
		}
	}
}

// ahead returns later-earlier, which may not fit in an int64.
func ahead(later, earlier int64) uint64 { return uint64(later) - uint64(earlier) }

// outlier counts t, whose TS is too far above the symbol clock, and says that it must be
// skipped, unless TS is near the receive time: then the symbol was just silent for long.
func (s *Shard) outlier(sym *symbol, t *Tick) bool {
	if t.TS <= t.Recv || ahead(t.TS, t.Recv) <= uint64(s.cfg.MaxTimeJump) {
		return false
	}
	if !sym.foreign { // the home shard has counted a foreign one
		s.stats.TimeOutliers++
	}
	return true
}

// drops counts t if it is stale or a duplicate and says whether a policy drops it. A
// tick above the symbol clock is neither. The home shard has counted a foreign one.
func (s *Shard) drops(sym *symbol, t *Tick) bool {
	last := &sym.last
	stale := t.TS < sym.clock
	duplicate := t.TS == last.TS && t.Price == last.Price && t.Bid == last.Bid && t.Ask == last.Ask &&
		t.DayVolume == last.DayVolume && t.Flags == last.Flags
	if stale && !sym.foreign {
		s.stats.Stale++
	}
	if duplicate && !sym.foreign {
		s.stats.Duplicates++
	}
	return stale && s.cfg.DropStale || duplicate && s.cfg.DropDuplicates
}

// evaluate runs the latest tick of sym through its series.
func (s *Shard) evaluate(sym *symbol) {
	in := &sym.last
	if in.TS != sym.clock {
		s.clocked = sym.last
		s.clocked.TS = sym.clock
		in = &s.clocked
	}
	s.tail = s.tail[:0]
	for _, ser := range sym.series {
		if v, ok := ser.values.Update(in); ok {
			s.advance(ser, v, sym)
		}
	}
	if len(s.deferred) > 0 {
		s.offerDeferred()
	}
	if len(sym.pairs)+len(sym.pairedBy) > 0 {
		s.evaluatePairs(sym)
	}
}

// advance gives ser the value v, which comes from the latest tick of from, and fires the
// slots that changed side.
func (s *Shard) advance(ser *series, v float64, from *symbol) {
	baseline := !ser.index.Ready()
	if baseline {
		// Moving to v from below and then from above yields every slot once, on the
		// side of v it starts on.
		ser.index.Move(math.Inf(-1))
		crossed, up := ser.index.Move(v)
		s.offerAll(ser, crossed, v, up, baseline, from)
		ser.index.Move(math.Inf(1))
	}
	if crossed, up := ser.index.Move(v); len(crossed) > 0 {
		s.offerAll(ser, crossed, v, up, baseline, from)
	}
}

func (s *Shard) offerAll(ser *series, crossed []uint32, v float64, up, baseline bool, from *symbol) {
	ev := event{
		tick: &from.last, now: ser.clock(), recv: from.last.Recv,
		value: v, hasValue: !ser.isPrice(), up: up, baseline: baseline,
		partial: ser.pair == nil,
	}
	if from != ser.sym {
		ev.by = from.name
	}
	for _, id := range crossed {
		if id != tombstone {
			s.offer(id, &ev)
		}
	}
	s.dropFinished()
}

func (s *Shard) offerDeferred() {
	for i := range s.deferred {
		d := &s.deferred[i]
		d.partial = false
		s.offer(d.slot, &d.event)
	}
	s.deferred = s.deferred[:0]
	s.dropFinished()
}

// holds reports whether the conditions of the slot's rule are met by the latest values.
func (sl *slot) holds() bool {
	for i := range sl.rule.All {
		c := &sl.rule.All[i]
		v, ok := sl.series.sym.find(c.Series).index.Value()
		if !ok || (v >= c.Level) != c.Above {
			return false
		}
	}
	return true
}

// offer fires the slot if its mode, its rearm policy and its conditions let it.
func (s *Shard) offer(id uint32, ev *event) {
	sl := s.slots.at(id)
	if ev.now < sl.until || !sl.mode.fires(ev.up, ev.baseline) {
		return
	}
	if sl.conditional {
		if ev.partial {
			s.deferred = append(s.deferred, deferredOffer{id, *ev})
			return
		}
		if !sl.holds() {
			return
		}
	}
	switch sl.rearm {
	case Once:
		s.finished = append(s.finished, id)
	case Cooldown:
		sl.until = ev.now + sl.rule.Cooldown
		if sl.until < ev.now {
			sl.until = math.MaxInt64
		}
	}
	if sl.prefix == nil {
		s.buildPrefix(sl)
	}
	if len(s.tail) == 0 {
		s.tail = s.cfg.Renderer.TickTail(s.tail, ev.tick, ev.by)
	}
	sl.fireNo++
	s.stats.Firings++

	b := s.out
	off := len(b.Payload)
	b.Payload = s.cfg.Renderer.Firing(b.Payload, sl.prefix, s.tail, ev.up, sl.fireNo, ev.value, ev.hasValue)
	b.Metas = append(b.Metas, FiringMeta{
		FireNo: sl.fireNo,
		Recv:   ev.recv,
		Slot:   id,
		Owner:  sl.owner,
		Off:    uint32(off),
		Len:    uint32(len(b.Payload) - off),
	})
	if len(b.Metas) >= s.cfg.FiringCap {
		s.emit()
	}
}

// dropFinished takes the finished slots out of their indexes.
func (s *Shard) dropFinished() {
	for _, id := range s.finished {
		sl := s.slots.at(id)
		sl.series.index.Remove(id, sl.rule.Level)
	}
	s.finished = s.finished[:0]
}

func (s *Shard) emit() {
	s.out = s.sink.Emit(s.out)
	s.out.Shard = s.cfg.ID
}

// Flush emits the pending firings, if there are any. Call it after every batch of
// input, or they wait for later firings to fill the batch.
func (s *Shard) Flush() {
	if len(s.out.Metas) > 0 {
		s.emit()
	}
}

// Stats must be called by the goroutine that owns the shard.
func (s *Shard) Stats() ShardStats {
	stats := s.stats
	stats.HistoryCapped = s.historyBudget.capped
	return stats
}
