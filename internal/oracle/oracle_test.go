package oracle

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"td-alerts/internal/domain"
)

const second = int64(1e9)

// kindVolumeOnly is the price on ticks with a volume and no value on the others.
const kindVolumeOnly domain.SeriesKind = 200

// kindClock is the timestamp in seconds.
const kindClock domain.SeriesKind = 201

type volumeOnly struct{}

func (volumeOnly) Update(t *Tick) (float64, bool) {
	return t.Price, t.Flags&domain.FlagVolume != 0
}

type clock struct{}

func (clock) Update(t *Tick) (float64, bool) { return float64(t.TS / second), true }

func init() {
	domain.RegisterSeries(kindClock, func(domain.SeriesSpec) (domain.Series, error) {
		return clock{}, nil
	})
	domain.RegisterSeries(kindVolumeOnly, func(domain.SeriesSpec) (domain.Series, error) {
		return volumeOnly{}, nil
	})
}

// path parses "price[@seconds][-]" items; "-" marks a tick without a volume.
// Without "@" the timestamp is the tick's number. Ticks arrive at their timestamps.
func path(t *testing.T, spec string) []Tick {
	t.Helper()
	items := strings.Fields(spec)
	ticks := make([]Tick, 0, len(items))
	for i, item := range items {
		tick := Tick{N: uint64(i + 1), TS: int64(i+1) * second, Flags: domain.FlagVolume}
		if rest, found := strings.CutSuffix(item, "-"); found {
			item, tick.Flags = rest, 0
		}
		price, at, hasTime := strings.Cut(item, "@")
		var err error
		if tick.Price, err = strconv.ParseFloat(price, 64); err != nil {
			t.Fatal(err)
		}
		if hasTime {
			s, err := strconv.ParseInt(at, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			tick.TS = s * second
		}
		tick.Recv = tick.TS
		ticks = append(ticks, tick)
	}
	return ticks
}

// rule returns a rule "r" at level 100 that fires every time, edited by edit.
func rule(mode domain.Mode, edit ...func(*Rule)) Rule {
	r := Rule{Rule: domain.Rule{ID: "r", Symbol: "AAPL", Mode: mode, Level: 100, Rearm: domain.Every}}
	for _, e := range edit {
		e(&r)
	}
	return r
}

func TestPoliciesDropTicks(t *testing.T) {
	tests := []struct {
		name     string
		policies Policies
		ticks    string
		wantN    []uint64
	}{
		{"duplicates", Policies{DropDuplicates: true}, "0@1 111@2 90@3 102@4 102@4 102@4 102@5", []uint64{1, 2, 3, 4, 7}},
		{"duplicates, volume missing once", Policies{DropDuplicates: true}, "99@1 99@1- 99@1-", []uint64{1, 2}},
		{"stale", Policies{DropStale: true}, "99@10 101@8 98@9 102@10 99@11", []uint64{1, 4, 5}},
		{"duplicate of the latest kept tick", Policies{true, true}, "99@10 101@8 99@10 98@10", []uint64{1, 4}},
		{"duplicate of a late tick", Policies{DropDuplicates: true}, "99@10 101@8 101@8 98@9", []uint64{1, 2, 4}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ticks := map[string][]Tick{"AAPL": path(t, tt.ticks)}
			var got []uint64
			for _, kept := range tt.policies.Kept(maps.All(ticks)) {
				for _, tick := range kept {
					got = append(got, tick.N)
				}
			}
			if !slices.Equal(got, tt.wantN) {
				t.Errorf("kept %v, want %v", got, tt.wantN)
			}
		})
	}
}

func TestSemanticsExamples(t *testing.T) {
	once := func(r *Rule) { r.Rearm = domain.Once }
	cooldown10 := func(r *Rule) { r.Rearm, r.Cooldown = domain.Cooldown, 10*second }
	wildcard := func(r *Rule) { r.Symbol = "*" }
	from := func(n uint64) func(*Rule) { return func(r *Rule) { r.From = n } }
	until := func(n uint64) func(*Rule) { return func(r *Rule) { r.Until = n } }
	level := func(l float64) func(*Rule) {
		return func(r *Rule) { r.Level, r.ID = l, fmt.Sprintf("r%v", l) }
	}
	pair := func(op domain.PairOp, other string) func(*Rule) {
		return func(r *Rule) {
			r.Pair, r.SeriesFromStart = &domain.PairSpec{Op: op, OtherSymbol: other}, true
		}
	}
	sparse := func(r *Rule) { r.Series.Kind, r.SeriesFromStart = kindVolumeOnly, true }
	// keepsSeries never fires; it keeps the series of the other rule running.
	keepsSeries := rule(domain.CrossAny, sparse, func(r *Rule) { r.ID, r.Level = "k", 0 })
	up := func(fireNo, n uint64) Fire { return Fire{"r", "AAPL", fireNo, n, true} }
	down := func(fireNo, n uint64) Fire { return Fire{"r", "AAPL", fireNo, n, false} }

	tests := []struct {
		name  string // starts with the number of the rule in docs/semantics.md
		ticks map[string]string
		rules []Rule
		want  []Fire
	}{
		{
			"2 late tick",
			map[string]string{"AAPL": "99@10 101@8"},
			[]Rule{rule(domain.CrossAny)},
			[]Fire{up(1, 2)},
		},
		{
			"3 cooldown on the symbol clock",
			map[string]string{"AAPL": "99@0 101@20 99@5 101@29 99@30"},
			[]Rule{rule(domain.CrossAny, cooldown10)},
			[]Fire{up(1, 2), down(2, 5)},
		},
		{
			"3 series on the symbol clock",
			map[string]string{"AAPL": "1@99 1@101 1@98 1@102"},
			[]Rule{rule(domain.CrossAny, func(r *Rule) { r.Series.Kind, r.SeriesFromStart = kindClock, true })},
			[]Fire{up(1, 2)},
		},
		{
			"4 tick without a value",
			map[string]string{"AAPL": "99- 101- 102 99- 98"},
			[]Rule{rule(domain.CrossAny, sparse)},
			[]Fire{down(1, 5)},
		},
		{
			"4 tick without a value advances the clock",
			map[string]string{"AAPL": "99@0 101@1 101@50- 99@2"},
			[]Rule{rule(domain.CrossAny, sparse, cooldown10)},
			[]Fire{up(1, 2), down(2, 4)},
		},
		{
			"6 equality is above",
			map[string]string{"AAPL": "99 100 100 99 100"},
			[]Rule{rule(domain.CrossAny)},
			[]Fire{up(1, 2), down(2, 4), up(3, 5)},
		},
		{
			"6 gap",
			map[string]string{"AAPL": "99 103"},
			[]Rule{
				rule(domain.CrossAny, level(99)), rule(domain.CrossAny, level(100)),
				rule(domain.CrossAny, level(101)), rule(domain.CrossAny, level(102)),
				rule(domain.CrossAny, level(103)), rule(domain.CrossAny, level(103.5)),
			},
			[]Fire{
				{"r100", "AAPL", 1, 2, true},
				{"r101", "AAPL", 1, 2, true},
				{"r102", "AAPL", 1, 2, true},
				{"r103", "AAPL", 1, 2, true},
			},
		},
		{
			"7 is_above",
			map[string]string{"AAPL": "101 102 99 100"},
			[]Rule{rule(domain.IsAbove)},
			[]Fire{up(1, 1), up(2, 4)},
		},
		{
			"7 is_below",
			map[string]string{"AAPL": "100 99 98 100"},
			[]Rule{rule(domain.IsBelow)},
			[]Fire{down(1, 2)},
		},
		{
			"8 baseline is silent",
			map[string]string{"AAPL": "101 102"},
			[]Rule{rule(domain.CrossUp)},
			nil,
		},
		{
			"9 is_above fires on insertion",
			map[string]string{"AAPL": "99 101 102"},
			[]Rule{rule(domain.IsAbove, from(2))},
			[]Fire{up(1, 2)},
		},
		{
			"9 crosses waits for a change",
			map[string]string{"AAPL": "99 101 102 99"},
			[]Rule{rule(domain.CrossAny, from(2))},
			[]Fire{down(1, 4)},
		},
		{
			"9 insertion without a value",
			map[string]string{"AAPL": "101- 102- 103"},
			[]Rule{keepsSeries, rule(domain.IsAbove, from(1), sparse)},
			[]Fire{up(1, 3)},
		},
		{
			"10 insertion uses the latest value",
			map[string]string{"AAPL": "101 99- 99"},
			[]Rule{keepsSeries, rule(domain.IsAbove, from(2), sparse)},
			[]Fire{up(1, 2)},
		},
		{
			"12 wildcard",
			map[string]string{"AAPL": "150 151", "MSFT": "50 50", "TSLA": "200"},
			[]Rule{rule(domain.IsAbove, wildcard, func(r *Rule) {
				r.FromBySymbol = map[string]uint64{"AAPL": 2, "MSFT": 1}
			})},
			[]Fire{up(1, 2), {"r", "TSLA", 1, 1, true}},
		},
		{
			"13 every",
			map[string]string{"AAPL": "99 101 99 101"},
			[]Rule{rule(domain.CrossUp)},
			[]Fire{up(1, 2), up(2, 4)},
		},
		{
			"14 once per symbol",
			map[string]string{"AAPL": "101 99 101", "MSFT": "99 101 99 101"},
			[]Rule{rule(domain.IsAbove, wildcard, once)},
			[]Fire{up(1, 1), {"r", "MSFT", 1, 2, true}},
		},
		{
			"15 cooldown ends inclusively",
			map[string]string{"AAPL": "101@0 99@9 101@10"},
			[]Rule{rule(domain.IsAbove, cooldown10)},
			[]Fire{up(1, 1), up(2, 3)},
		},
		{
			"15 insertion firing starts a cooldown",
			map[string]string{"AAPL": "101@20 101@5 99@29 101@29 99@30"},
			[]Rule{rule(domain.IsAbove, cooldown10, from(2)), rule(domain.CrossDown, func(r *Rule) { r.ID = "s" })},
			[]Fire{up(1, 2), {"s", "AAPL", 1, 3, false}, {"s", "AAPL", 2, 5, false}},
		},
		{
			"16 crossing inside a cooldown",
			map[string]string{"AAPL": "99@0 101@1 99@5 99@11 101@12"},
			[]Rule{rule(domain.CrossAny, cooldown10)},
			[]Fire{up(1, 2), up(2, 5)},
		},
		{
			"17 update",
			map[string]string{"AAPL": "99 101 99"},
			[]Rule{
				rule(domain.IsAbove, once, until(2)),
				rule(domain.IsAbove, once, from(2), func(r *Rule) { r.Level = 100.5 }),
			},
			[]Fire{up(1, 2), up(2, 2)},
		},
		{
			"18 deletion",
			map[string]string{"AAPL": "99 101 99", "MSFT": "99 101"},
			[]Rule{
				rule(domain.CrossAny, until(2)),
				rule(domain.CrossAny, wildcard, func(r *Rule) {
					r.ID, r.UntilBySymbol = "w", map[string]uint64{"AAPL": 1}
				}),
			},
			[]Fire{up(1, 2)},
		},
		{
			"27 two series of one symbol",
			map[string]string{"AAPL": "10 10 12 8"},
			[]Rule{rule(domain.CrossAny, pair(domain.Diff, "AAPL"), func(r *Rule) {
				r.Level, r.Pair.Other = 0, domain.SeriesSpec{Kind: domain.KindSMA, N: 2}
			})},
			[]Fire{down(1, 4)},
		},
		{
			"27 ratio of two symbols",
			map[string]string{"AAPL": "90@1 70@4", "MSFT": "50@2 40@3"},
			[]Rule{rule(domain.CrossAny, pair(domain.Ratio, "MSFT"), func(r *Rule) { r.Level = 2 })},
			[]Fire{up(1, 2), down(2, 2)},
		},
		{
			"27 ratio to zero has no value",
			map[string]string{"AAPL": "90@1 70@4", "MSFT": "90@2 0@3 70@5 10@6"},
			[]Rule{rule(domain.CrossAny, pair(domain.Ratio, "MSFT"), func(r *Rule) { r.Level = 2 })},
			[]Fire{up(1, 4)},
		},
		{
			"27 operand without a new value",
			map[string]string{"AAPL": "100@1 50@3- 50@4", "MSFT": "0@2"},
			[]Rule{rule(domain.CrossAny, sparse, pair(domain.Diff, "MSFT"))},
			[]Fire{down(1, 3)},
		},
		{
			"27 cooldown on the later clock",
			map[string]string{"AAPL": "0@1", "MSFT": "0@2 -100@3 0@12 -100@14"},
			[]Rule{rule(domain.CrossUp, cooldown10, pair(domain.Diff, "MSFT"))},
			[]Fire{up(1, 2), up(2, 4)},
		},
		{
			"30 deletion between ticks of the other symbol",
			map[string]string{"AAPL": "0@1 0@9", "MSFT": "0@2 -100@3 0@4"},
			[]Rule{rule(domain.CrossAny, pair(domain.Diff, "MSFT"), until(1), func(r *Rule) { r.OtherUntil = 2 })},
			[]Fire{up(1, 2)},
		},
		{
			"31 suppressed firing does not happen",
			map[string]string{"AAPL": "90 100 101 95 104"},
			[]Rule{rule(domain.CrossUp, once, func(r *Rule) {
				mean := domain.SeriesSpec{Kind: domain.KindSMA, N: 2}
				r.All, r.SeriesFromStart = []domain.Condition{{Series: mean, Above: true, Level: 99}}, true
			})},
			[]Fire{up(1, 5)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ticks := map[string][]Tick{}
			for symbol, spec := range tt.ticks {
				ticks[symbol] = path(t, spec)
			}
			report, err := Check(tt.rules, maps.All(ticks), tt.want)
			if err != nil {
				t.Fatal(err)
			}
			if !report.Clean() || report.Expected != len(tt.want) {
				t.Errorf("%+v", report)
			}
		})
	}
}

// naive evaluates one slot by walking docs/semantics.md literally: it keeps the
// side and looks at every tick. firedBefore counts the firings of earlier versions.
func naive(r *Rule, symbol string, ticks []Tick, firedBefore uint64) []Fire {
	var fires []Fire
	var value float64
	var hasValue, above, hasSide bool
	var now, quietUntil int64
	series, err := domain.NewSeries(r.Series)
	if err != nil {
		panic(err)
	}
	from, until := r.From, r.Until
	if r.Symbol == "*" {
		from, until = r.FromBySymbol[symbol], r.UntilBySymbol[symbol]
	}
	fire := func(n uint64, up bool) {
		if r.Rearm == domain.Once && len(fires) > 0 ||
			r.Rearm == domain.Cooldown && len(fires) > 0 && now < quietUntil {
			return
		}
		quietUntil = now + r.Cooldown
		fires = append(fires, Fire{r.ID, symbol, firedBefore + uint64(len(fires)+1), n, up})
	}
	for i := range ticks {
		t := &ticks[i]
		now = max(now, t.TS)
		clocked := *t
		clocked.TS = now
		v, ok := series.Update(&clocked)
		if ok {
			value, hasValue = v, true
		}
		if t.N < from || until != 0 && t.N > until {
			continue
		}
		if t.N > from && !ok || !hasValue {
			continue
		}
		side := value >= r.Level
		switch {
		case !hasSide:
			if r.Mode == domain.IsAbove && side || r.Mode == domain.IsBelow && !side {
				fire(t.N, side)
			}
		case side && !above && r.Mode != domain.CrossDown && r.Mode != domain.IsBelow:
			fire(t.N, true)
		case !side && above && r.Mode != domain.CrossUp && r.Mode != domain.IsAbove:
			fire(t.N, false)
		}
		above, hasSide = side, true
	}
	return fires
}

// randomCase returns a world small enough for every combination of mode,
// rearm, insertion and deletion to meet equal prices, gaps and late ticks.
func randomCase(rng *rand.Rand, symbols, ticksPerSymbol, rules int) (map[string][]Tick, []Rule) {
	ticks := map[string][]Tick{}
	for s := range symbols {
		ts := make([]Tick, ticksPerSymbol)
		price, clock := 10, int64(100)
		for i := range ts {
			price = min(max(price+rng.IntN(5)-2, 0), 20)
			if rng.IntN(20) == 0 {
				price = rng.IntN(21)
			}
			clock += int64(rng.IntN(3))
			ts[i] = Tick{N: uint64(i + 1), Price: float64(price) / 10, TS: (clock - int64(rng.IntN(3))) * second}
			if rng.IntN(3) > 0 {
				ts[i].Flags = domain.FlagVolume
			}
		}
		ticks[fmt.Sprintf("S%d", s)] = ts
	}
	life := func() (from, until uint64) {
		if rng.IntN(2) == 0 {
			from = uint64(rng.IntN(ticksPerSymbol + 1))
		}
		if rng.IntN(3) == 0 {
			until = max(from, 1)
			until += uint64(rng.IntN(ticksPerSymbol + 1 - int(until)))
		}
		return from, until
	}
	rs := make([]Rule, rules, 2*rules+1)
	for i := range rs {
		r := &rs[i]
		r.Rule = domain.Rule{
			ID:       fmt.Sprintf("r%d", i),
			Symbol:   fmt.Sprintf("S%d", rng.IntN(symbols)),
			Mode:     domain.Mode(rng.IntN(5)),
			Level:    float64(rng.IntN(45)-2) / 20,
			Rearm:    domain.Rearm(rng.IntN(3)),
			Cooldown: int64(1+rng.IntN(5)) * second,
		}
		r.From, r.Until = life()
		if rng.IntN(3) == 0 {
			r.Series.Kind, r.SeriesFromStart = kindVolumeOnly, true
		}
		if rng.IntN(5) == 0 {
			r.Symbol = "*"
			r.FromBySymbol = map[string]uint64{}
			deleted := rng.IntN(2) == 0
			if deleted {
				r.UntilBySymbol = map[string]uint64{}
			}
			for symbol := range ticks {
				from, until := life()
				r.FromBySymbol[symbol] = from
				if deleted {
					r.UntilBySymbol[symbol] = max(from, until, 1)
				}
			}
		}
	}
	for i := range rules {
		r := &rs[i]
		if r.Symbol == "*" || rng.IntN(3) > 0 {
			continue
		}
		first, last := max(r.From, 1), uint64(ticksPerSymbol)
		if r.Until != 0 {
			last = r.Until
		}
		updated := *r
		updated.Mode, updated.Rearm = domain.Mode(rng.IntN(5)), domain.Rearm(rng.IntN(3))
		updated.From = first + uint64(rng.IntN(int(last-first)+1))
		r.Until = updated.From
		rs = append(rs, updated)
	}
	// Keeps the series running, so that rules inserted later are predictable.
	rs = append(rs, rule(domain.CrossAny, func(r *Rule) {
		r.Symbol, r.Level, r.Series.Kind, r.SeriesFromStart = "*", 1, kindVolumeOnly, true
	}))
	return ticks, rs
}

func TestCheckMatchesNaiveEvaluation(t *testing.T) {
	fired := 0
	for seed := range uint64(300) {
		ticks, rules := randomCase(rand.New(rand.NewPCG(seed, 1)), 3, 60, 40)
		var want []Fire
		fireNo := map[[2]string]uint64{}
		for i := range rules {
			for symbol := range ticks {
				if rules[i].Symbol == symbol || rules[i].Symbol == "*" {
					slot := [2]string{rules[i].ID, symbol}
					fires := naive(&rules[i], symbol, ticks[symbol], fireNo[slot])
					fireNo[slot] += uint64(len(fires))
					want = append(want, fires...)
				}
			}
		}
		report, err := Check(rules, maps.All(ticks), want)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		if !report.Clean() {
			t.Fatalf("seed %d: %+v", seed, report)
		}
		fired += len(want)
	}
	if fired == 0 {
		t.Fatal("no rule ever fired")
	}
}

func TestOracleCatchesFaults(t *testing.T) {
	ticks := map[string][]Tick{"AAPL": path(t, "99 101 99 101 99"), "MSFT": path(t, "99 101")}
	rules := []Rule{rule(domain.CrossAny, func(r *Rule) { r.Symbol = "*" })}
	correct := []Fire{
		{"r", "AAPL", 1, 2, true},
		{"r", "MSFT", 1, 2, true},
		{"r", "AAPL", 2, 3, false},
		{"r", "AAPL", 3, 4, true},
		{"r", "AAPL", 4, 5, false},
	}
	tests := []struct {
		name                            string
		fault                           func([]Fire) []Fire
		duplicates, missing, unexpected int
	}{
		{"none", func(f []Fire) []Fire { return f }, 0, 0, 0},
		{"lost", func(f []Fire) []Fire { return slices.Delete(f, 2, 3) }, 0, 1, 0},
		{"repeated", func(f []Fire) []Fire { return append(f, f[2]) }, 1, 0, 0},
		{"shifted n", func(f []Fire) []Fire { f[2].N++; return f }, 0, 0, 1},
		{"wrong direction", func(f []Fire) []Fire { f[2].Up = true; return f }, 0, 0, 1},
		{"one too many", func(f []Fire) []Fire { return append(f, Fire{"r", "AAPL", 5, 5, true}) }, 0, 0, 1},
		{"fire_no 0", func(f []Fire) []Fire { f[0].FireNo = 0; return f }, 0, 1, 1},
		{"unknown rule", func(f []Fire) []Fire { f[0].RuleID = "x"; return f }, 0, 1, 1},
		{"unknown symbol", func(f []Fire) []Fire { f[0].Symbol = "TSLA"; return f }, 0, 1, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.fault(slices.Clone(correct))
			report, err := Check(rules, maps.All(ticks), got)
			if err != nil {
				t.Fatal(err)
			}
			if report.Expected != len(correct) || report.Got != len(got) ||
				report.Duplicates != tt.duplicates || report.Missing != tt.missing || report.Unexpected != tt.unexpected ||
				len(report.FirstDuplicates) != tt.duplicates || len(report.FirstMissing) != tt.missing ||
				len(report.FirstUnexpected) != tt.unexpected {
				t.Errorf("%+v", report)
			}
			if clean := tt.duplicates+tt.missing+tt.unexpected == 0; report.Clean() != clean {
				t.Errorf("Clean() = %v", report.Clean())
			}
		})
	}
}

func TestCheckRefusesToGuess(t *testing.T) {
	pairWith := func(other string) func(*Rule) {
		return func(r *Rule) { r.Pair, r.SeriesFromStart = &domain.PairSpec{OtherSymbol: other}, true }
	}
	at := func(from, until uint64) Rule {
		return rule(domain.CrossAny, func(r *Rule) { r.From, r.Until = from, until })
	}
	tests := []struct {
		name  string
		rules []Rule
	}{
		{"series with an unknown start", []Rule{rule(domain.CrossAny, func(r *Rule) { r.From, r.Series.Kind = 1, kindVolumeOnly })}},
		{"inserted at a tick that never came", []Rule{at(4, 0)}},
		{"inserted at a tick of an unseen symbol", []Rule{rule(domain.CrossAny, func(r *Rule) { r.Symbol, r.From = "MSFT", 1 })}},
		{"deleted before it was inserted", []Rule{at(2, 1)}},
		{"deleted at a tick that never came", []Rule{at(0, 4)}},
		{"deleted at a tick of an unseen symbol", []Rule{rule(domain.CrossAny, func(r *Rule) { r.Symbol, r.Until = "MSFT", 1 })}},
		{"wildcard deletion forgets a symbol", []Rule{rule(domain.CrossAny, func(r *Rule) {
			r.Symbol = "*"
			r.FromBySymbol, r.UntilBySymbol = map[string]uint64{"AAPL": 1}, map[string]uint64{}
		})}},
		{"two live versions of one rule", []Rule{at(0, 0), at(2, 0)}},
		{"ID reused after a deletion", []Rule{at(0, 1), at(2, 0)}},
		{"update changes the symbol", []Rule{at(0, 1), rule(domain.CrossAny, func(r *Rule) { r.Symbol = "MSFT" })}},
		{"pair inserted between two ticks", []Rule{rule(domain.CrossAny, pairWith("MSFT"), func(r *Rule) { r.From = 1 })}},
		{"pair without an arrival order", []Rule{rule(domain.CrossAny, pairWith("TSLA"))}},
		{"pair deleted at a tick of the other symbol that never came", []Rule{rule(domain.CrossAny, pairWith("MSFT"), func(r *Rule) {
			r.Until, r.OtherUntil = 1, 1
		})}},
		{"update of a pair rule", []Rule{
			rule(domain.CrossAny, pairWith("MSFT"), func(r *Rule) { r.Until = 1 }), at(1, 0),
		}},
		{"series without a live rule in between", []Rule{
			rule(domain.CrossAny, func(r *Rule) { r.Series.Kind, r.SeriesFromStart, r.Until = kindVolumeOnly, true, 1 }),
			rule(domain.CrossAny, func(r *Rule) {
				r.ID, r.Series.Kind, r.SeriesFromStart, r.From = "s", kindVolumeOnly, true, 2
			}),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ticks := map[string][]Tick{"AAPL": path(t, "99 101 99"), "TSLA": path(t, "50 50@2")}
			if report, err := Check(tt.rules, maps.All(ticks), nil); err == nil {
				t.Errorf("no error, report %+v", report)
			}
		})
	}
}

// BenchmarkCheck has the size of the slice gate: 5 million ticks of 100 symbols
// against 10,000 rules, a tenth of them wildcards.
func BenchmarkCheck(b *testing.B) {
	const symbols, perSymbol, rulesTotal = 100, 50_000, 10_000
	rng := rand.New(rand.NewPCG(1, 1))
	ticks := map[string][]Tick{}
	for s := range symbols {
		ts, step := make([]Tick, perSymbol), 500
		for i := range ts {
			step = min(max(step+rng.IntN(5)-2, 0), 999)
			ts[i] = Tick{N: uint64(i + 1), TS: int64(i) * second, Price: float64(step) / 20}
		}
		ticks[fmt.Sprintf("S%d", s)] = ts
	}
	rules := make([]Rule, rulesTotal)
	for i := range rules {
		rules[i].Rule = domain.Rule{
			ID: fmt.Sprintf("r%d", i), Symbol: fmt.Sprintf("S%d", i%symbols),
			Level: float64(rng.IntN(1000)) / 20, Rearm: domain.Every,
		}
		if i%10 == 0 {
			rules[i].Symbol = "*"
		}
	}
	var got []Fire
	rulesOn := groupBySymbol(rules)
	for symbol, ts := range ticks {
		slots, err := evaluate(symbol, livesOn(symbol, rulesOn), ts)
		if err != nil {
			b.Fatal(err)
		}
		for _, s := range slots {
			for i, e := range s.events {
				got = append(got, Fire{s.ruleID, symbol, uint64(i + 1), e.n, e.up})
			}
		}
	}
	for b.Loop() {
		report, err := Check(rules, maps.All(ticks), got)
		if err != nil || !report.Clean() {
			b.Fatal(report, err)
		}
	}
	b.ReportMetric(float64(symbols*perSymbol)*float64(b.N)/b.Elapsed().Seconds(), "ticks/s")
	b.ReportMetric(float64(len(got)), "firings")
}
