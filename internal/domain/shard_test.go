package domain_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"td-alerts/internal/adapters/render"
	"td-alerts/internal/domain"
	"td-alerts/internal/race"
)

// kindVolumeMean is a series with memory and with ticks that give no value: the
// mean price of the ticks with a volume in the last Window ns.
const kindVolumeMean domain.SeriesKind = 200

func init() {
	domain.RegisterSeries(kindVolumeMean, func(s domain.SeriesSpec) (domain.Series, error) {
		if s.Window <= 0 {
			return nil, errors.New("window: must be positive")
		}
		return &volumeMean{window: s.Window}, nil
	})
}

type volumeMean struct {
	window int64
	ticks  []domain.Tick
}

func (m *volumeMean) Update(t *domain.Tick) (float64, bool) {
	if t.Flags&domain.FlagVolume == 0 {
		return 0, false
	}
	m.ticks = append(m.ticks, *t)
	var sum, n float64
	for _, old := range m.ticks {
		if t.TS-old.TS < m.window {
			sum += old.Price
			n++
		}
	}
	return sum / n, true
}

// plainText renders a firing as "rule symbol level ts n (by) up fire_no value".
type plainText struct{}

func (plainText) RulePrefix(dst []byte, r *domain.Rule, symbol string) []byte {
	return fmt.Appendf(dst, "%s %s L=%v", r.ID, symbol, r.Level)
}

func (plainText) TickTail(dst []byte, t *domain.Tick, symbol string) []byte {
	dst = fmt.Appendf(dst, " ts=%d n=%d", t.TS, t.N)
	if symbol != "" {
		dst = fmt.Appendf(dst, " by=%s", symbol)
	}
	return dst
}

func (plainText) Firing(dst, prefix, tail []byte, up bool, fireNo uint64, v float64, hasValue bool) []byte {
	dst = append(append(dst, prefix...), tail...)
	return fmt.Appendf(dst, " up=%t no=%d value=%v/%t", up, fireNo, v, hasValue)
}

// recorder keeps what a shard emits, one line per firing.
type recorder struct {
	t     testing.TB
	cap   int
	got   []string
	slots map[uint32]string
}

func (r *recorder) Emit(b *domain.FiringBatch) *domain.FiringBatch {
	if len(b.Metas) == 0 || len(b.Metas) > r.cap || b.Shard != 3 {
		r.t.Fatalf("batch of shard %d with %d firings", b.Shard, len(b.Metas))
	}
	for _, m := range b.Metas {
		line := string(b.Payload[m.Off : m.Off+m.Len])
		r.got = append(r.got, fmt.Sprintf("%s owner=%d recv=%d meta=%d", line, m.Owner, m.Recv, m.FireNo))

		pair, _, _ := strings.Cut(line, " L=")
		if known, ok := r.slots[m.Slot]; ok && known != pair {
			r.t.Fatalf("slot %d was %s and is now %s", m.Slot, known, pair)
		}
		r.slots[m.Slot] = pair
	}
	// The engine's sink may overwrite the batch right away.
	for i := range b.Payload {
		b.Payload[i] = '#'
	}
	return &domain.FiringBatch{}
}

// naive evaluates rules the way docs/semantics.md words them. Every event, a tick
// or a command, returns its firings in any order.
type naive struct {
	maxSymbols     int
	maxSlots       int // of wildcard rules, 0 = no limit
	historyTicks   int
	dropStale      bool
	dropDuplicates bool
	maxTimeJump    int64 // 0 = off
	symbols        map[string]*naiveSymbol
	seen           []string
	wildcards      []string       // IDs of the live ones in the order they were added
	reach          map[string]int // by ID: how many of seen, from the first on, they evaluate
	rules          map[string]*domain.Rule
	slots          map[[2]string]*naiveSlot // by rule and symbol
	pairs          map[naivePairKey]*naivePair
	stats          domain.ShardStats
}

type naiveSymbol struct {
	ticked   bool
	foreign  bool
	last     domain.Tick
	now      int64
	retained []domain.Tick // with TS set to the symbol clock
	series   map[domain.SeriesSpec]*naiveSeries
}

type naiveSeries struct {
	domain.Series
	value    float64
	produced bool
}

type naivePairKey struct {
	symbol string
	series domain.SeriesSpec
	domain.PairSpec
}

type naivePair struct {
	value          float64
	produced, gave bool // ever, on the latest tick
}

type naiveSlot struct {
	hasSide, above bool
	fired          bool // since the last insertion
	firedAt        int64
	fireNo         uint64
}

func (s *naiveSeries) feed(t domain.Tick) bool {
	v, ok := s.Update(&t)
	if ok {
		s.value, s.produced = v, true
	}
	return ok
}

func (e *naive) symbol(name string) *naiveSymbol {
	if e.symbols[name] == nil {
		e.symbols[name] = &naiveSymbol{series: map[domain.SeriesSpec]*naiveSeries{}}
	}
	return e.symbols[name]
}

// evaluated lists the symbols on which r has a slot.
func (e *naive) evaluated(r *domain.Rule) []string {
	if r.Symbol == "*" {
		return e.seen[:e.reach[r.ID]]
	}
	return []string{r.Symbol}
}

// extend gives the wildcard rule slots on the symbols it has none on, while there are any.
func (e *naive) extend(id string) {
	used := 0
	for _, n := range e.reach {
		used += n
	}
	for want := min(len(e.seen), e.maxSymbols); e.reach[id] < want; e.reach[id]++ {
		if e.maxSlots > 0 && used >= e.maxSlots {
			e.stats.WildcardRefused += uint64(want - e.reach[id])
			return
		}
		used++
	}
}

// running returns the series of the symbol and starts it if need be.
func (e *naive) running(name string, spec domain.SeriesSpec) *naiveSeries {
	sym := e.symbol(name)
	if sym.series[spec] == nil {
		created, err := domain.NewSeries(spec)
		if err != nil {
			panic(err)
		}
		sym.series[spec] = &naiveSeries{Series: created}
		for _, t := range sym.retained {
			sym.series[spec].feed(t)
		}
	}
	return sym.series[spec]
}

func pairKey(r *domain.Rule) naivePairKey { return naivePairKey{r.Symbol, r.Series, *r.Pair} }

// combine gives the pair a value if both operands have one that fits.
func (e *naive) combine(key naivePairKey) {
	p := e.pairs[key]
	a, b := e.running(key.symbol, key.series), e.running(key.OtherSymbol, key.Other)
	if !a.produced || !b.produced || key.Op == domain.Ratio && b.value == 0 {
		return
	}
	p.value, p.produced, p.gave = a.value-b.value, true, true
	if key.Op == domain.Ratio {
		p.value = a.value / b.value
	}
}

// settle creates the series, pairs and slots that live rules need and drops the unused.
func (e *naive) settle() {
	series, pairs := map[*naiveSeries]bool{}, map[naivePairKey]bool{}
	for _, r := range e.rules {
		for _, name := range e.evaluated(r) {
			series[e.running(name, r.Series)] = true
			for _, c := range r.All {
				series[e.running(name, c.Series)] = true
			}
			if e.slots[[2]string{r.ID, name}] == nil {
				e.slots[[2]string{r.ID, name}] = &naiveSlot{}
			}
		}
		if r.Pair == nil {
			continue
		}
		key := pairKey(r)
		series[e.running(key.OtherSymbol, key.Other)] = true
		pairs[key] = true
		if e.pairs[key] == nil {
			e.pairs[key] = &naivePair{}
			e.combine(key)
		}
	}
	maps.DeleteFunc(e.pairs, func(key naivePairKey, _ *naivePair) bool { return !pairs[key] })
	for name, sym := range e.symbols {
		maps.DeleteFunc(sym.series, func(_ domain.SeriesSpec, s *naiveSeries) bool { return !series[s] })
		if (sym.foreign || !sym.ticked) && len(sym.series) == 0 {
			delete(e.symbols, name)
		}
	}
}

// value returns the latest value of r on the symbol and the clock of the slot.
func (e *naive) value(r *domain.Rule, name string) (v float64, produced bool, now int64) {
	sym := e.symbols[name]
	if r.Pair != nil {
		p := e.pairs[pairKey(r)]
		return p.value, p.produced, max(sym.now, e.symbols[r.Pair.OtherSymbol].now)
	}
	return sym.series[r.Series].value, sym.series[r.Series].produced, sym.now
}

// step evaluates r on the symbol name after a tick of the symbol by.
func (e *naive) step(r *domain.Rule, name, by string, recv int64) []string {
	slot := e.slots[[2]string{r.ID, name}]
	v, _, now := e.value(r, name)
	above := v >= r.Level
	baseline := !slot.hasSide
	changed := slot.hasSide && slot.above != above
	slot.hasSide, slot.above = true, above

	var selected bool
	switch r.Mode {
	case domain.CrossAny:
		selected = changed
	case domain.CrossUp:
		selected = changed && above
	case domain.CrossDown:
		selected = changed && !above
	case domain.IsAbove:
		selected = (changed || baseline) && above
	case domain.IsBelow:
		selected = (changed || baseline) && !above
	}
	for _, c := range r.All {
		s := e.symbols[name].series[c.Series]
		selected = selected && s.produced && (s.value >= c.Level) == c.Above
	}
	switch {
	case !selected,
		slot.fired && r.Rearm == domain.Once,
		slot.fired && r.Rearm == domain.Cooldown && now-slot.firedAt < r.Cooldown:
		return nil
	}
	slot.fired, slot.firedAt = true, now
	slot.fireNo++
	e.stats.Firings++
	cause, t := "", e.symbols[by].last
	if by != name {
		cause = " by=" + by
	}
	return []string{fmt.Sprintf("%s %s L=%v ts=%d n=%d%s up=%t no=%d value=%v/%t owner=%d recv=%d meta=%d",
		r.ID, name, r.Level, t.TS, t.N, cause, above, slot.fireNo, v, r.Pair != nil || r.Series.Kind != domain.KindLast,
		r.OwnerIdx, recv, slot.fireNo)}
}

// content is what makes two ticks of a symbol duplicates.
func content(t domain.Tick) domain.Tick {
	t.N, t.Recv, t.LongOff = 0, 0, 0
	return t
}

func (e *naive) tick(name string, t domain.Tick) (fired []string) {
	foreign := t.Flags&domain.FlagForeign != 0
	if foreign {
		e.stats.Foreign++
		if e.symbols[name] == nil { // no pair rule needs it
			return nil
		}
	} else {
		e.stats.Ticks++
	}
	sym := e.symbol(name)
	if !sym.ticked {
		sym.ticked, sym.foreign, sym.now = true, foreign, t.TS
		if !foreign {
			e.seen = append(e.seen, name)
			for _, id := range e.wildcards {
				if len(e.seen) > e.maxSymbols {
					break
				}
				if e.reach[id] == len(e.seen)-1 {
					e.extend(id)
				} else { // it was refused an earlier one
					e.stats.WildcardRefused++
				}
			}
			e.settle()
		}
	} else {
		if jump := e.maxTimeJump; jump > 0 && t.TS > sym.now+jump && t.TS > t.Recv+jump {
			if !foreign {
				e.stats.TimeOutliers++
			}
			return nil
		}
		stale, duplicate := t.TS < sym.now, content(t) == content(sym.last)
		if stale && !foreign {
			e.stats.Stale++
		}
		if duplicate && !foreign {
			e.stats.Duplicates++
		}
		if stale && e.dropStale || duplicate && e.dropDuplicates {
			return nil
		}
	}
	sym.last, sym.now = t, max(sym.now, t.TS)
	clocked := t
	clocked.TS = sym.now
	sym.retained = append(sym.retained, clocked)
	if foreign {
		sym.retained = []domain.Tick{clocked}
	} else if len(sym.retained) > max(e.historyTicks, 1) {
		sym.retained = sym.retained[1:]
	}
	gave := map[domain.SeriesSpec]bool{}
	for spec, s := range sym.series {
		gave[spec] = s.feed(clocked)
	}
	for key, p := range e.pairs {
		p.gave = false
		if key.symbol == name && gave[key.series] || key.OtherSymbol == name && gave[key.Other] {
			e.combine(key)
		}
	}
	overflow := false
	for _, r := range e.rules {
		switch {
		case r.Pair != nil:
			if e.pairs[pairKey(r)].gave {
				fired = append(fired, e.step(r, r.Symbol, name, t.Recv)...)
			}
		case !slices.Contains(e.evaluated(r), name):
			overflow = overflow || r.Symbol == "*" && !foreign && slices.Index(e.seen, name) >= e.maxSymbols
		case gave[r.Series]:
			fired = append(fired, e.step(r, name, name, t.Recv)...)
		}
	}
	if overflow {
		e.stats.WildcardOverflow++
	}
	return fired
}

func (e *naive) ack(r *domain.Rule) domain.RuleAck {
	a := domain.RuleAck{RuleID: r.ID}
	if r.Symbol != "*" {
		a.N = e.symbol(r.Symbol).last.N
		if r.Pair != nil {
			a.OtherN, a.HasOther = e.symbol(r.Pair.OtherSymbol).last.N, true
		}
		return a
	}
	a.SymbolN = map[string]uint64{}
	for _, name := range e.evaluated(r) {
		a.SymbolN[name] = e.symbols[name].last.N
	}
	return a
}

func (e *naive) add(rules []*domain.Rule) (acks []domain.RuleAck, fired []string) {
	for _, r := range rules {
		if r.Symbol == "*" {
			if e.rules[r.ID] == nil {
				e.wildcards = append(e.wildcards, r.ID)
			}
			e.extend(r.ID)
		}
		e.rules[r.ID] = r
	}
	e.settle()
	for _, r := range rules {
		ack := e.ack(r)
		for _, name := range e.evaluated(r) {
			slot := e.slots[[2]string{r.ID, name}]
			*slot = naiveSlot{fireNo: slot.fireNo}
			v, produced, _ := e.value(r, name)
			if !produced {
				continue
			}
			if r.Symbol != "*" {
				ack.Baseline, ack.HasBaseline = v, true
			}
			fired = append(fired, e.step(r, name, name, 0)...)
		}
		acks = append(acks, ack)
	}
	return acks, fired
}

func (e *naive) remove(ids []string) (acks []domain.RuleAck) {
	for _, id := range ids {
		if r := e.rules[id]; r != nil {
			acks = append(acks, e.ack(r))
			delete(e.rules, id)
			delete(e.reach, id)
			e.wildcards = slices.DeleteFunc(e.wildcards, func(w string) bool { return w == id })
		}
	}
	e.settle()
	return acks
}

func (e *naive) finalStats() domain.ShardStats {
	e.stats.Symbols = len(e.seen)
	for _, r := range e.rules {
		e.stats.Slots += len(e.evaluated(r))
	}
	return e.stats
}

func TestShardMatchesNaive(t *testing.T) {
	const (
		runs       = 1000
		firingCap  = 3
		maxSymbols = 3
	)
	named := []string{"AAPL", "MSFT", "EUR/USD", "A SYMBOL OF MORE THAN 16 BYTES"}
	// No rule names the last symbol: its ticks carry the hash of another one.
	all := append(slices.Clone(named), "COLLISION")
	// Their ticks are foreign. They matter only to pair rules.
	far := []string{"FAR", "A FAR SYMBOL OF MORE THAN 16 BYTES"}
	others := append(slices.Clone(named), far...)

	for seed := range uint64(runs) {
		rng := rand.New(rand.NewPCG(seed, 4))
		rec := &recorder{t: t, cap: firingCap, slots: map[uint32]string{}}
		historyTicks := rng.IntN(8)
		dropStale, dropDuplicates := seed&1 != 0, seed&2 != 0
		maxSlots := max(rng.IntN(20)-8, 0)
		maxTimeJump := int64(max(rng.IntN(20)-8, 0))
		shard := domain.NewShard(domain.ShardConfig{
			ID: 3, Shards: 4, MaxSymbols: maxSymbols, MaxWildcardSlots: maxSlots, FiringCap: firingCap, HistoryTicks: historyTicks,
			DropStale: dropStale, DropDuplicates: dropDuplicates, MaxTimeJump: maxTimeJump, Renderer: plainText{},
		}, rec, &domain.FiringBatch{})
		want := &naive{
			maxSymbols:     maxSymbols,
			maxSlots:       maxSlots,
			reach:          map[string]int{},
			historyTicks:   historyTicks,
			dropStale:      dropStale,
			dropDuplicates: dropDuplicates,
			maxTimeJump:    maxTimeJump,
			symbols:        map[string]*naiveSymbol{},
			rules:          map[string]*domain.Rule{},
			slots:          map[[2]string]*naiveSlot{},
			pairs:          map[naivePairKey]*naivePair{},
		}
		var (
			events  [][]string
			symbols = map[string]string{} // of every rule ID ever used
			n       = map[string]uint64{}
			sent    = map[string]domain.Tick{} // the latest tick
			clock   = int64(rng.IntN(20) - 10)
			nextID  int
		)
		liveIDs := func() []string {
			return slices.Sorted(maps.Keys(want.rules))
		}
		randomSeries := func() (s domain.SeriesSpec) {
			if rng.IntN(3) == 0 {
				s = domain.SeriesSpec{Kind: kindVolumeMean, Window: int64(1 + rng.IntN(8))}
			}
			return s
		}
		randomRule := func() *domain.Rule {
			r := &domain.Rule{
				OwnerIdx: uint32(rng.IntN(3)),
				Mode:     domain.Mode(rng.IntN(5)),
				Level:    float64(rng.IntN(5)),
				Rearm:    domain.Rearm(rng.IntN(3)),
			}
			if r.Rearm == domain.Cooldown {
				r.Cooldown = int64(1 + rng.IntN(8))
			}
			r.Series = randomSeries()
			if ids := liveIDs(); len(ids) > 0 && rng.IntN(3) == 0 {
				r.ID = ids[rng.IntN(len(ids))]
				r.Symbol = symbols[r.ID]
			} else {
				nextID++
				r.ID = fmt.Sprintf("r%d", nextID)
				r.Symbol = named[rng.IntN(len(named))]
				if rng.IntN(3) == 0 {
					r.Symbol = "*"
				}
				symbols[r.ID] = r.Symbol
			}
			for range rng.IntN(6) - 3 {
				r.All = append(r.All, domain.Condition{Series: randomSeries(), Above: rng.IntN(2) == 0, Level: float64(rng.IntN(5))})
			}
			if r.Symbol != "*" && rng.IntN(2) == 0 {
				r.Pair = &domain.PairSpec{
					Op: domain.PairOp(rng.IntN(2)), OtherSymbol: others[rng.IntN(len(others))], Other: randomSeries(),
				}
			}
			return r
		}

		for range 50 {
			switch rng.IntN(8) {
			case 0, 1:
				var rules []*domain.Rule
				size, large := 1+rng.IntN(4), rng.IntN(100) == 0
				if large { // finished slots then make LevelIndex.Remove compact
					size = 300
				}
				for range size {
					r := randomRule()
					if large && rng.IntN(8) > 0 {
						r.Rearm, r.Cooldown = domain.Once, 0
					}
					if !slices.ContainsFunc(rules, func(o *domain.Rule) bool { return o.ID == r.ID }) {
						rules = append(rules, r)
					}
				}
				if ids := liveIDs(); len(ids) > 0 && rng.IntN(8) == 0 {
					moved := *want.rules[ids[rng.IntN(len(ids))]]
					moved.Symbol = "ELSEWHERE"
					refused := append(slices.DeleteFunc(slices.Clone(rules), func(r *domain.Rule) bool {
						return r.ID == moved.ID
					}), &moved)
					if ack := shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: refused}); ack.Err == nil || ack.Rules != nil {
						t.Fatalf("seed %d: a rule moved to another symbol: %+v", seed, ack)
					}
				}
				acks, fired := want.add(rules)
				events = append(events, fired)
				got := shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: rules})
				checkAck(t, seed, got, acks)
			case 2:
				ids := liveIDs()
				rng.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
				ids = append(ids[:rng.IntN(min(len(ids), 3)+1)], "unknown")
				acks := want.remove(ids)
				got := shard.Exec(domain.Command{Kind: domain.CmdDelete, RuleIDs: ids})
				checkAck(t, seed, got, acks)
			case 3:
				shard.Flush()
			default:
				var b domain.Batch
				for range 1 + rng.IntN(4) {
					name, foreign := all[rng.IntN(len(all))], uint8(0)
					if rng.IntN(3) == 0 {
						name, foreign = far[rng.IntN(len(far))], domain.FlagForeign
					}
					clock += int64(rng.IntN(4))
					tick := domain.Tick{
						TS:    clock - int64(rng.IntN(2)*rng.IntN(6)),
						Price: float64(rng.IntN(11)-1) / 2,
						Recv:  clock - int64(rng.IntN(30)-10),
					}
					if rng.IntN(20) == 0 {
						tick.TS += int64(rng.IntN(30))
					}
					if rng.IntN(10) < 6 {
						tick.Flags = domain.FlagVolume
					}
					if previous, ok := sent[name]; ok && rng.IntN(4) == 0 {
						previous.Recv = tick.Recv
						tick = previous
						switch rng.IntN(12) { // all but one field repeated
						case 0:
							tick.TS++
						case 1:
							tick.Price++
						case 2:
							tick.Bid++
						case 3:
							tick.Ask++
						case 4:
							tick.DayVolume++
						case 5:
							tick.Flags ^= domain.FlagVolume
						}
					}
					tick.Flags |= foreign
					n[name]++
					tick.N = n[name]
					b.Ticks = append(b.Ticks, tick)
					last := &b.Ticks[len(b.Ticks)-1]
					b.SetSymbol(last, []byte(name))
					if name == "COLLISION" {
						last.SymHash = domain.HashSymbol([]byte(named[0]))
					}
					sent[name] = *last
					events = append(events, want.tick(name, *last))
				}
				shard.Apply(&b)
				b.Reset()
			}
		}
		shard.Flush()
		shard.Flush()

		rest := rec.got
		for i, fired := range events {
			k := min(len(fired), len(rest))
			got := slices.Sorted(slices.Values(rest[:k]))
			slices.Sort(fired)
			if !slices.Equal(got, fired) {
				t.Fatalf("seed %d, event %d:\ngot  %q\nwant %q", seed, i, got, fired)
			}
			rest = rest[k:]
		}
		if len(rest) > 0 {
			t.Fatalf("seed %d: unexpected firings %q", seed, rest)
		}
		if got, want := shard.Stats(), want.finalStats(); got != want {
			t.Fatalf("seed %d: stats %+v, want %+v", seed, got, want)
		}
	}
}

func checkAck(t *testing.T, seed uint64, got domain.Ack, want []domain.RuleAck) {
	t.Helper()
	if got.Err != nil || got.Shard != 3 || len(got.Rules) != len(want) {
		t.Fatalf("seed %d: ack %+v, want rules %+v", seed, got, want)
	}
	for i := range want {
		if !reflect.DeepEqual(got.Rules[i], want[i]) {
			t.Fatalf("seed %d: ack %+v, want %+v", seed, got.Rules[i], want[i])
		}
	}
}

// replay applies a feed whose tick 5 repeats tick 4 and whose tick 6 is late. A mean of 3
// rises through 100 on tick 4 and falls on the repetition, the price falls on 3 and 6.
func replay(t *testing.T, cfg domain.ShardConfig) ([]string, domain.ShardStats) {
	t.Helper()
	rec := &recorder{t: t, cap: 8, slots: map[uint32]string{}}
	cfg.ID, cfg.FiringCap, cfg.Renderer = 3, 8, plainText{}
	shard := domain.NewShard(cfg, rec, &domain.FiringBatch{})
	shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: []*domain.Rule{
		{ID: "mean", Symbol: "AAPL", Series: domain.SeriesSpec{Kind: domain.KindSMA, N: 3}, Level: 100, Rearm: domain.Every},
		{ID: "price", Symbol: "AAPL", Mode: domain.CrossDown, Level: 100, Rearm: domain.Every},
	}})
	b := ticks("AAPL", 0, 111, 90, 102, 102, 90)
	for i, ts := range []int64{1, 2, 3, 4, 4, 2} {
		b.Ticks[i].TS = ts
	}
	shard.Apply(b)
	shard.Flush()
	return rec.got, shard.Stats()
}

func TestPoliciesOffCountButKeep(t *testing.T) {
	got, stats := replay(t, domain.ShardConfig{})
	want := []string{
		"price AAPL L=100 ts=3 n=3 up=false no=1 value=90/false owner=0 recv=1 meta=1",
		"mean AAPL L=100 ts=4 n=4 up=true no=1 value=101/true owner=0 recv=1 meta=1",
		"mean AAPL L=100 ts=4 n=5 up=false no=2 value=98/true owner=0 recv=1 meta=2",
		"price AAPL L=100 ts=2 n=6 up=false no=2 value=90/false owner=0 recv=1 meta=2",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if stats.Stale != 1 || stats.Duplicates != 1 {
		t.Errorf("%+v", stats)
	}
}

func TestDuplicateMessageFiresOnceWhenEnabled(t *testing.T) {
	got, stats := replay(t, domain.ShardConfig{DropStale: true, DropDuplicates: true})
	want := []string{
		"price AAPL L=100 ts=3 n=3 up=false no=1 value=90/false owner=0 recv=1 meta=1",
		"mean AAPL L=100 ts=4 n=4 up=true no=1 value=101/true owner=0 recv=1 meta=1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if stats.Stale != 1 || stats.Duplicates != 1 {
		t.Errorf("%+v", stats)
	}
}

func TestCommandWithUnknownSeriesAppliesNothing(t *testing.T) {
	rec := &recorder{t: t, cap: 8, slots: map[uint32]string{}}
	shard := domain.NewShard(domain.ShardConfig{ID: 3, MaxSymbols: 1, FiringCap: 8, Renderer: plainText{}}, rec, &domain.FiringBatch{})
	ack := shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: []*domain.Rule{
		{ID: "good", Symbol: "AAPL", Mode: domain.IsAbove, Level: 1},
		{ID: "bad", Symbol: "AAPL", Series: domain.SeriesSpec{Kind: 250}},
	}})
	if ack.Err == nil {
		t.Error("no error")
	}
	shard.Apply(ticks("AAPL", 2))
	shard.Flush()
	if len(rec.got) > 0 {
		t.Errorf("fired %q", rec.got)
	}
}

func TestInsertAboveLevelFiresOnce(t *testing.T) {
	rec := &recorder{t: t, cap: 8, slots: map[uint32]string{}}
	shard := domain.NewShard(domain.ShardConfig{ID: 3, MaxSymbols: 1, FiringCap: 8, Renderer: plainText{}}, rec, &domain.FiringBatch{})
	b := ticks("AAPL", 99, 101)
	shard.Apply(b)
	shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: []*domain.Rule{
		{ID: "r", Symbol: "AAPL", Mode: domain.IsAbove, Level: 100, Rearm: domain.Every},
	}})
	b.Ticks[0].N, b.Ticks[0].Price = 3, 102
	b.Ticks[1].N = 4
	shard.Apply(b)
	shard.Flush()
	want := []string{"r AAPL L=100 ts=0 n=2 up=true no=1 value=101/false owner=0 recv=0 meta=1"}
	if !slices.Equal(rec.got, want) {
		t.Errorf("got %q, want %q", rec.got, want)
	}
}

func TestForeignTickFiresOnlyPairs(t *testing.T) {
	rec := &recorder{t: t, cap: 8, slots: map[uint32]string{}}
	shard := domain.NewShard(domain.ShardConfig{ID: 3, MaxSymbols: 8, FiringCap: 8, Renderer: plainText{}}, rec, &domain.FiringBatch{})
	shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: []*domain.Rule{
		{ID: "any", Symbol: "*", Level: 100, Rearm: domain.Every},
		{ID: "spread", Symbol: "AAPL", Pair: &domain.PairSpec{OtherSymbol: "MSFT"}, Level: 10, Rearm: domain.Every},
	}})
	foreign := ticks("MSFT", 95, 85)
	for i := range foreign.Ticks {
		foreign.Ticks[i].Flags = domain.FlagForeign
	}
	shard.Apply(ticks("AAPL", 99))
	shard.Apply(foreign)
	shard.Apply(ticks("AAPL", 99, 101))
	shard.Flush()
	want := []string{
		"spread AAPL L=10 ts=0 n=2 by=MSFT up=true no=1 value=14/true owner=0 recv=1 meta=1",
		"any AAPL L=100 ts=0 n=2 up=true no=1 value=101/false owner=0 recv=1 meta=1",
	}
	if !slices.Equal(rec.got, want) {
		t.Errorf("got %q, want %q", rec.got, want)
	}
	if got, want := shard.Stats(), (domain.ShardStats{Ticks: 3, Foreign: 2, Duplicates: 1, Firings: 2, Symbols: 1, Slots: 2}); got != want {
		t.Errorf("stats %+v, want %+v", got, want)
	}
}

func TestDeletedWildcardRulesReleaseTheirMemory(t *testing.T) {
	const symbols, cycles = 1000, 200
	shard, _ := newCountedShard(0)
	for i := range symbols {
		shard.Apply(ticks(fmt.Sprintf("SYM%d", i), 1))
	}
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before := heap()
	for i := range cycles {
		id := fmt.Sprint(i)
		shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: []*domain.Rule{{ID: id, Symbol: "*", Level: 2}}})
		shard.Exec(domain.Command{Kind: domain.CmdDelete, RuleIDs: []string{id}})
	}
	// Every cycle uses 1000 new slots of 64 bytes.
	if grown := heap() - before; grown > cycles*symbols*64/10 {
		t.Errorf("the heap grew by %d bytes", grown)
	}
	runtime.KeepAlive(shard)
}

// countingSink counts firings and hands the same batches back.
type countingSink struct {
	spare   *domain.FiringBatch
	firings int
	largest int
	slots   map[uint32]int // nil: not recorded
}

func (c *countingSink) Emit(b *domain.FiringBatch) *domain.FiringBatch {
	c.firings += len(b.Metas)
	c.largest = max(c.largest, len(b.Metas))
	if c.slots != nil {
		for _, m := range b.Metas {
			c.slots[m.Slot]++
		}
	}
	empty := c.spare
	empty.Metas, empty.Payload = empty.Metas[:0], empty.Payload[:0]
	c.spare = b
	return empty
}

const firingCap = 256

func newCountedShard(historyTicks int) (*domain.Shard, *countingSink) {
	sink := &countingSink{spare: &domain.FiringBatch{}}
	return domain.NewShard(domain.ShardConfig{
		Shards: 1, MaxSymbols: 1000, FiringCap: firingCap, HistoryTicks: historyTicks, Renderer: render.New(),
	}, sink, &domain.FiringBatch{}), sink
}

// ladder returns n rules on symbol at the levels 1..n, in random order.
func ladder(symbol string, n int, rearm domain.Rearm) []*domain.Rule {
	rules := make([]*domain.Rule, n)
	for i, p := range rand.New(rand.NewPCG(1, 2)).Perm(n) {
		rules[i] = &domain.Rule{
			ID: fmt.Sprintf("%s-%d", symbol, i), Owner: "u1", Symbol: symbol, Level: float64(p + 1), Rearm: rearm,
		}
	}
	return rules
}

// ticks returns a batch with one tick of symbol per price, numbered from 1.
func ticks(symbol string, prices ...float64) *domain.Batch {
	b := &domain.Batch{Ticks: make([]domain.Tick, len(prices))}
	for i, p := range prices {
		b.Ticks[i] = domain.Tick{Price: p, N: uint64(i + 1), Recv: 1}
		b.SetSymbol(&b.Ticks[i], []byte(symbol))
	}
	return b
}

func TestOneTickCrosses100kLevels(t *testing.T) {
	const n = 100_000
	shard, sink := newCountedShard(4096)
	sink.slots = map[uint32]int{}
	shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: ladder("AAPL", n, domain.Once)})
	shard.Apply(ticks("AAPL", 0, n, 0, n))
	shard.Flush()
	if sink.firings != n || len(sink.slots) != n {
		t.Errorf("%d firings of %d rules, want one of each of %d", sink.firings, len(sink.slots), n)
	}
	if sink.largest > firingCap {
		t.Errorf("a batch of %d firings, want at most %d", sink.largest, firingCap)
	}
}

func TestApplyDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	for _, tt := range []struct {
		name   string
		prices []float64
		fires  bool
	}{
		{"quiet", []float64{100.25, 100.75}, false},
		{"firing", []float64{0, 1000}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const historyTicks = 64
			shard, sink := newCountedShard(historyTicks)
			rules := append(ladder("AAPL", 500, domain.Every), ladder("*", 500, domain.Every)...)
			mean := domain.SeriesSpec{Kind: domain.KindSMA, N: 2}
			for _, r := range rules[:250] {
				r.All = []domain.Condition{{Series: mean, Above: true, Level: 100}}
			}
			rules = append(rules, &domain.Rule{
				ID: "pair", Owner: "u1", Symbol: "MSFT", Pair: &domain.PairSpec{OtherSymbol: "AAPL"}, Level: -500, Rearm: domain.Every,
			})
			shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: rules})
			shard.Apply(ticks("MSFT", 0.5))
			b := ticks("AAPL", tt.prices...)
			for range historyTicks {
				shard.Apply(b)
			}
			sink.firings = 0
			if allocs := testing.AllocsPerRun(100, func() { shard.Apply(b) }); allocs != 0 {
				t.Errorf("%v allocations per batch", allocs)
			}
			if (sink.firings > 0) != tt.fires {
				t.Errorf("%d firings", sink.firings)
			}
		})
	}
}

func BenchmarkApply(b *testing.B) {
	const batchTicks = 256
	run := func(b *testing.B, shard *domain.Shard, sink *countingSink, batch *domain.Batch) {
		shard.Apply(batch)
		sink.firings = 0
		b.ReportAllocs()
		for b.Loop() {
			shard.Apply(batch)
		}
		ns := float64(b.Elapsed().Nanoseconds())
		b.ReportMetric(ns/float64(b.N*len(batch.Ticks)), "ns/tick")
		if sink.firings > 0 {
			b.ReportMetric(ns/float64(sink.firings), "ns/firing")
		}
	}
	b.Run("quiet", func(b *testing.B) {
		const symbols = 100
		shard, sink := newCountedShard(4096)
		batch := &domain.Batch{Ticks: make([]domain.Tick, 2*symbols)}
		for i := range batch.Ticks {
			name := fmt.Sprintf("SYM%d", i%symbols)
			batch.Ticks[i].Price = 50.25 + float64(i/symbols)/2
			batch.SetSymbol(&batch.Ticks[i], []byte(name))
			if i < symbols {
				shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: ladder(name, 100, domain.Every)})
			}
		}
		run(b, shard, sink, batch)
	})
	b.Run("storm", func(b *testing.B) {
		shard, sink := newCountedShard(4096)
		shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: ladder("AAPL", 10_000, domain.Every)})
		run(b, shard, sink, ticks("AAPL", 0, 10_000))
	})
	b.Run("skew_100k_rules", func(b *testing.B) {
		const rules = 100_000
		shard, sink := newCountedShard(4096)
		shard.Exec(domain.Command{Kind: domain.CmdAdd, Rules: ladder("AAPL", rules, domain.Every)})
		// A random walk of small steps that crosses about one level every other tick.
		rng := rand.New(rand.NewPCG(3, 4))
		prices := make([]float64, batchTicks)
		price := float64(rules) / 2
		for i := range prices {
			price += rng.Float64()*2 - 1
			prices[i] = price
		}
		run(b, shard, sink, ticks("AAPL", prices...))
	})
}
