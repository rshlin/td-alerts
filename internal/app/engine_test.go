package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/scan"
	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/adapters/render"
	"td-alerts/internal/adapters/transport/inproc"
	"td-alerts/internal/domain"
	"td-alerts/internal/flood"
	"td-alerts/internal/oracle"
	"td-alerts/internal/ports"
	"td-alerts/internal/race"
)

func testSettings() Settings {
	return Settings{Shards: 4, BatchTicks: 256, FiringCap: 256, InlineLimit: 64, ReadBuffer: 64 << 10, MaxSymbols: 1000, MaxWildcardSlots: 1e6, MaxPending: 1024}
}

// storedRules is a RuleStore that can only be listed.
type storedRules struct {
	ports.RuleStore
	rules []*domain.Rule
}

func (s storedRules) List(context.Context, string) ([]*domain.Rule, error) { return s.rules, nil }

// start runs an engine that finds rules in its store. shutdown cancels Run and
// waits for it.
func start(tb testing.TB, s Settings, journal ports.Journal, rules ...*domain.Rule) (e *Engine, shutdown func()) {
	tb.Helper()
	e = NewEngine(s, Deps{
		Journal:    journal,
		Store:      storedRules{rules: rules},
		NewDecoder: func() ports.Decoder { return scan.New(decoder.Options{}) },
		Renderer:   render.New(),
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	return e, func() {
		tb.Helper()
		cancel()
		if err := <-done; err != nil {
			tb.Errorf("Run: %v", err)
		}
	}
}

// fires reads what the log holds at the time of the call, in the order of delivery.
func fires(tb testing.TB, log *firelog.Log) []oracle.Fire {
	tb.Helper()
	head := log.Head()
	cursor := log.Open("", 0, true)
	defer cursor.Close()
	got := make([]oracle.Fire, 0, head)
	buf := make([]byte, 0, 256<<10)
	for uint64(len(got)) < head {
		out, _, resync, err := cursor.Next(tb.Context(), buf)
		if err != nil || resync {
			tb.Fatalf("cursor: resync=%v, %v", resync, err)
		}
		for line := range bytes.Lines(out) {
			data, ok := bytes.CutPrefix(line, []byte("data: "))
			if !ok {
				continue
			}
			var f struct {
				RuleID string `json:"rule_id"`
				Symbol string
				FireNo uint64 `json:"fire_no"`
				N      uint64
				Dir    string
			}
			if err := json.Unmarshal(data, &f); err != nil {
				tb.Fatalf("%v in %s", err, data)
			}
			got = append(got, oracle.Fire{RuleID: f.RuleID, Symbol: f.Symbol, FireNo: f.FireNo, N: f.N, Up: f.Dir == "up"})
		}
	}
	return got
}

func every(id, symbol string, level float64) *domain.Rule {
	return &domain.Rule{ID: id, Owner: "u1", Symbol: symbol, Level: level, Rearm: domain.Every}
}

func price(symbol string, n int, price float64) string {
	return fmt.Sprintf(`{"event":"price","symbol":%q,"timestamp":%d,"price":%g,"n":%d}`, symbol, 1592249566+n, price, n)
}

type stream struct {
	io.Reader
	io.Writer
}

func ingest(tb testing.TB, e *Engine, r io.Reader) {
	tb.Helper()
	if err := e.Ingest(tb.Context(), stream{r, io.Discard}, framing.NDJSON()); err != nil {
		tb.Fatalf("Ingest: %v", err)
	}
}

// choppy returns between 1 and 300 bytes per Read.
type choppy struct {
	rest []byte
	rng  *rand.Rand
}

func (c *choppy) Read(p []byte) (int, error) {
	if len(c.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), 1+c.rng.IntN(1+c.rng.IntN(300)))], c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func TestIngestSplitAnywhere(t *testing.T) {
	var feed []byte
	want := []oracle.Fire{}
	for n := 1; n <= 400; n++ {
		p := 99.0
		if n%3 == 0 {
			p = 101
		}
		if n%3 != 2 && n > 1 {
			want = append(want, oracle.Fire{RuleID: "r", Symbol: "A-SYMBOL-LONGER-THAN-16", FireNo: uint64(len(want) + 1), N: uint64(n), Up: n%3 == 0})
		}
		msg := price("a-symbol-longer-than-16", n, p)
		switch {
		case n == 200:
			feed = append(feed, "["+msg+","...)
		case n > 200 && n < 250:
			feed = append(feed, msg+","...)
		case n == 250:
			feed = append(feed, msg+"]\r\n"...)
		case n == 400: // no line end
			feed = append(feed, msg...)
		default:
			feed = append(feed, msg+"\n"...)
		}
	}
	s := testSettings()
	s.ReadBuffer = 512 // the array is larger
	for seed := range uint64(30) {
		log := firelog.New(firelog.Config{})
		e, shutdown := start(t, s, log, every("r", "A-SYMBOL-LONGER-THAN-16", 100))
		ingest(t, e, &choppy{rest: feed, rng: rand.New(rand.NewPCG(seed, 0))})
		shutdown()
		if got := fires(t, log); !slices.Equal(got, want) {
			t.Fatalf("seed %d: got %d firings %v, want %d", seed, len(got), got, len(want))
		}
	}
}

func TestMalformedMessageIsCountedAndSkipped(t *testing.T) {
	log := firelog.New(firelog.Config{})
	e, shutdown := start(t, testSettings(), log, every("r", "AAPL", 100))
	ingest(t, e, strings.NewReader(strings.Join([]string{
		price("AAPL", 1, 99),
		`{"event":"price","symbol":"AAPL","price":`,
		`[` + price("AAPL", 2, 101) + `,{"symbol":"AAPL"}]`,
		price("AAPL", 3, 102),
	}, "\n")))
	shutdown()
	want := []oracle.Fire{{RuleID: "r", Symbol: "AAPL", FireNo: 1, N: 3, Up: true}}
	if got := fires(t, log); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if s := e.Stats(); s.Malformed != 2 || s.Ticks != 2 {
		t.Errorf("malformed %d, ticks %d, want 2 and 2", s.Malformed, s.Ticks)
	}
}

// A timestamp far in the future must not end the cooldowns of the symbol for good.
func TestTimeOutlierIsCountedAndSkipped(t *testing.T) {
	logged := captureLog(t)
	log := firelog.New(firelog.Config{})
	settings := testSettings()
	settings.MaxTimeJump = 24 * time.Hour
	rule := every("r", "AAPL", 100)
	rule.Rearm, rule.Cooldown = domain.Cooldown, int64(10*time.Second)
	e, shutdown := start(t, settings, log, rule)
	future := int(time.Now().Add(25*time.Hour).Unix()) - 1592249566
	ingest(t, e, strings.NewReader(strings.Join([]string{
		price("AAPL", 0, 99),
		price("AAPL", 15, 101),
		price("AAPL", future, 99),
		price("AAPL", future, 99),
		price("AAPL", 30, 99),
		price("AAPL", 60*60*48, 101), // a gap of two days up to a time long past
	}, "\n")))
	shutdown()
	want := []oracle.Fire{
		{RuleID: "r", Symbol: "AAPL", FireNo: 1, N: 15, Up: true},
		{RuleID: "r", Symbol: "AAPL", FireNo: 2, N: 30},
		{RuleID: "r", Symbol: "AAPL", FireNo: 3, N: 60 * 60 * 48, Up: true},
	}
	if got := fires(t, log); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if s := e.Stats(); s.TimeOutliers != 2 || s.Ticks != 6 {
		t.Errorf("%d time outliers of %d ticks, want 2 of 6", s.TimeOutliers, s.Ticks)
	}
	if n := strings.Count(logged.String(), "MAX_TIME_JUMP"); n != 1 {
		t.Errorf("%d warnings: %s", n, logged)
	}
}

// heldLog does not append before release is closed, and then slowly.
type heldLog struct {
	*firelog.Log
	release chan struct{}
}

func (h *heldLog) Append(b *domain.FiringBatch, emitNS int64) {
	<-h.release
	time.Sleep(time.Millisecond)
	h.Log.Append(b, emitNS)
}

func TestShutdownDeliversEverything(t *testing.T) {
	const ticks = 2000
	var feed strings.Builder
	for n := range ticks {
		feed.WriteString(price("AAPL", n+1, 99+2*float64(n%2)) + "\n")
	}
	log := &heldLog{firelog.New(firelog.Config{}), make(chan struct{})}
	e, shutdown := start(t, testSettings(), log, every("r", "AAPL", 100))
	ingest(t, e, strings.NewReader(feed.String()))

	ours, theirs := net.Pipe()
	defer func() { _ = theirs.Close() }()
	silent := make(chan error, 1)
	go func() { silent <- e.Ingest(context.Background(), ours, framing.NDJSON()) }()
	if _, err := io.WriteString(theirs, `{"event":"heartbeat"}`+"\n"); err != nil {
		t.Fatal(err)
	}

	// The journal is stuck, so a command cannot be answered, but it still counts.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	late := every("late", "AAPL", 100)
	late.Mode = domain.IsAbove
	if _, err := e.CreateRules(ctx, []*domain.Rule{late}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("CreateRules with a stuck journal: %v", err)
	}

	stopped := make(chan struct{})
	go func() { shutdown(); close(stopped) }()
	if err := <-silent; !errors.Is(err, ErrStopped) {
		t.Errorf("Ingest of a silent connection: %v, want ErrStopped", err)
	}
	if _, err := e.CreateRules(t.Context(), nil); !errors.Is(err, ErrStopped) {
		t.Errorf("CreateRules after the stop: %v, want ErrStopped", err)
	}
	select {
	case <-stopped:
		t.Error("Run returned before the firings were appended")
	default:
	}
	close(log.release)
	<-stopped

	got := fires(t, log.Log)
	byRule := map[string]int{}
	for _, f := range got {
		byRule[f.RuleID]++
	}
	if byRule["r"] != ticks-1 || byRule["late"] != 1 {
		t.Errorf("got %v firings, want %d of r and 1 of late", byRule, ticks-1)
	}
}

func TestOnlyTheOwnerDeletesARule(t *testing.T) {
	log := firelog.New(firelog.Config{})
	e, shutdown := start(t, testSettings(), log, every("r", "AAPL", 100))
	for _, unknown := range [][2]string{{"u2", "r"}, {"u1", "x"}} {
		if _, err := e.DeleteRule(t.Context(), unknown[0], unknown[1]); !errors.Is(err, ports.ErrRuleNotFound) {
			t.Errorf("delete %v: %v", unknown, err)
		}
	}
	ingest(t, e, strings.NewReader(price("AAPL", 1, 99)+"\n"+price("AAPL", 2, 101)+"\n"))
	if _, err := e.DeleteRule(t.Context(), "u1", "r"); err != nil {
		t.Error(err)
	}
	ingest(t, e, strings.NewReader(price("AAPL", 3, 99)+"\n"))
	shutdown()
	if got := fires(t, log); len(got) != 1 {
		t.Errorf("got %v, want the firing before the deletion", got)
	}
}

// kindRefused is a series that cannot be created on call 3 of refusedCalls.
const kindRefused domain.SeriesKind = 200

var refusedCalls atomic.Int32

func init() {
	domain.RegisterSeries(kindRefused, func(domain.SeriesSpec) (domain.Series, error) {
		if refusedCalls.Add(1) == 3 {
			return nil, errors.New("refused")
		}
		return domain.NewSeries(domain.SeriesSpec{})
	})
}

func TestRejectedRulesLeaveNoTrace(t *testing.T) {
	log := firelog.New(firelog.Config{})
	e, shutdown := start(t, testSettings(), log, every("r", "AAPL", 100))
	for _, symbol := range []string{"MSFT", "*"} {
		if _, err := e.CreateRules(t.Context(), []*domain.Rule{every("new", "AAPL", 100), every("r", symbol, 100)}); err == nil {
			t.Errorf("an update changed the symbol to %s", symbol)
		}
	}
	// A newer program may have stored such a rule.
	for what, edit := range map[string]func(*domain.Rule){
		"mode":    func(r *domain.Rule) { r.Mode = 200 },
		"rearm":   func(r *domain.Rule) { r.Rearm = 200 },
		"pair.op": func(r *domain.Rule) { r.Pair = &domain.PairSpec{Op: 200, OtherSymbol: "MSFT"} },
	} {
		unknown := every("m", "AAPL", 100)
		edit(unknown)
		if _, err := e.CreateRules(t.Context(), []*domain.Rule{every("new", "AAPL", 100), unknown}); err == nil {
			t.Errorf("no error for a %s that nothing implements", what)
		}
	}
	// The engine makes call 1. One shard refuses this command, the other three apply it.
	refusedCalls.Store(0)
	refused := every("w", "*", 100)
	refused.Series.Kind = kindRefused
	if _, err := e.CreateRules(t.Context(), []*domain.Rule{refused}); err == nil {
		t.Error("no error although a shard refused the rule")
	}
	if _, err := e.DeleteRule(t.Context(), "u1", "w"); !errors.Is(err, ports.ErrRuleNotFound) {
		t.Errorf("delete of a refused rule: %v", err)
	}
	var feed strings.Builder
	want := []oracle.Fire{{RuleID: "r", Symbol: "AAPL", FireNo: 1, N: 2, Up: true}}
	for _, symbol := range []string{"AAPL", "MSFT", "A", "B", "C", "D", "E", "F", "G", "H"} {
		feed.WriteString(price(symbol, 1, 99) + "\n" + price(symbol, 2, 101) + "\n")
	}
	ingest(t, e, strings.NewReader(feed.String()))
	shutdown()
	if got := fires(t, log); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// The second of two wildcard rules gets only the slots that the first one has left.
func TestWildcardSlotsAreLimited(t *testing.T) {
	logged := captureLog(t)
	settings := testSettings()
	settings.Shards, settings.MaxWildcardSlots = 2, 6 // 3 per shard
	e, shutdown := start(t, settings, firelog.New(firelog.Config{}))
	var feed strings.Builder
	var perShard [2]int
	for i := 0; perShard != [2]int{2, 2}; i++ {
		symbol := fmt.Sprintf("S%d", i)
		if at := &perShard[e.placement.of(domain.HashSymbol([]byte(symbol)))]; *at < 2 {
			*at++
			feed.WriteString(price(symbol, 1, 99) + "\n")
		}
	}
	ingest(t, e, strings.NewReader(feed.String()))
	acks, err := e.CreateRules(t.Context(), []*domain.Rule{every("all", "*", 1), every("rest", "*", 1)})
	if err != nil || len(acks) != 2 {
		t.Fatalf("%d acks, %v", len(acks), err)
	}
	for _, ack := range acks {
		if want := map[string]int{"all": 4, "rest": 2}[ack.RuleID]; len(ack.SymbolN) != want {
			t.Errorf("rule %s evaluates %v, want %d symbols", ack.RuleID, ack.SymbolN, want)
		}
	}
	if _, err := e.CreateRules(t.Context(), []*domain.Rule{every("named", "S0", 1), every("none", "*", 1)}); err != nil {
		t.Error(err)
	}
	shutdown()
	if s := e.Stats(); s.Slots != 7 || s.WildcardRefused != 2+4 {
		t.Errorf("%d slots, %d refused, want 7 and 6", s.Slots, s.WildcardRefused)
	}
	if n := strings.Count(logged.String(), "MAX_WILDCARD_SLOTS"); n != 1 {
		t.Errorf("%d warnings: %s", n, logged)
	}
}

// TestFloodMatchesOracle changes rules while a flood runs at full speed.
func TestFloodMatchesOracle(t *testing.T) {
	const ticks = 250_000
	g := flood.New(flood.Config{
		Seed: 1, Symbols: 20, Ticks: ticks, Skew: 0.2, GapProb: 0.1, TSStep: 20 * time.Millisecond,
		Late: 0.05, Duplicate: 0.05,
	})
	rng := rand.New(rand.NewPCG(2, 0))
	rules := make([]*domain.Rule, 1000)
	for i := range rules {
		s := &g.Symbols()[rng.IntN(20)]
		r := &domain.Rule{
			ID: fmt.Sprintf("r%d", i), Owner: fmt.Sprintf("u%d", i%20), Symbol: s.Name,
			Mode: domain.Mode(i % 5), Rearm: domain.Rearm(i % 3),
			Level: s.Price(100 + rng.IntN(800)),
		}
		if r.Rearm == domain.Cooldown {
			r.Cooldown = int64(1+rng.IntN(60)) * int64(time.Second)
		}
		if i%7 == 0 && i < 760 { // present before the first tick, see oracle.Rule.SeriesFromStart
			r.Series = domain.SeriesSpec{Kind: domain.KindSMA, N: 5}
		}
		rules[i] = r
	}
	wildcard := every("w", "*", g.Symbols()[0].Price(500))
	wildcard.Mode = domain.IsAbove

	settings := testSettings()
	settings.BatchTicks, settings.FiringCap = 8, 4 // small enough for full queues
	settings.DropStale, settings.DropDuplicates = true, true
	log := firelog.New(firelog.Config{})
	e, shutdown := start(t, settings, log, rules[:760]...)
	lives := map[string]*oracle.Rule{}
	for _, r := range rules[:760] {
		lives[r.ID] = &oracle.Rule{Rule: *r, SeriesFromStart: true}
	}
	create := func(rules ...*domain.Rule) {
		acks, err := e.CreateRules(t.Context(), rules)
		if err != nil || len(acks) != len(rules) {
			t.Errorf("CreateRules: %d acks for %d rules, %v", len(acks), len(rules), err)
			return
		}
		for _, r := range rules {
			lives[r.ID] = &oracle.Rule{Rule: *r}
		}
		for _, ack := range acks {
			lives[ack.RuleID].From, lives[ack.RuleID].FromBySymbol = ack.N, ack.SymbolN
		}
	}
	remove := func(r *domain.Rule) {
		ack, err := e.DeleteRule(t.Context(), r.Owner, r.ID)
		if err != nil || ack.N == 0 && len(ack.SymbolN) == 0 {
			t.Errorf("delete %s: ack %+v, %v", r.ID, ack, err)
		}
		lives[r.ID].Until, lives[r.ID].UntilBySymbol = ack.N, ack.SymbolN
	}

	// The stream goes on while the changes of a mark are made, except at the last one.
	marks := make(chan int, 8)
	changed := make(chan struct{})
	go func() {
		defer close(changed)
		for i := range marks {
			if i == 2 {
				create(wildcard)
			}
			create(rules[760+i*30 : 790+i*30]...)
			for _, r := range rules[i*30 : i*30+20] {
				remove(r)
			}
			if i == 7 {
				remove(wildcard)
			}
			e.Stats()
		}
	}()
	calls := 0
	fill := func(dst []byte) (int, bool) {
		if calls++; calls%60 == 0 && calls <= 8*60 {
			marks <- calls/60 - 1
			if calls == 8*60 {
				close(marks)
				<-changed
			}
		}
		return g.Fill(dst)
	}
	conn, err := inproc.New(fill).Open(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, e, conn)
	if calls <= 8*60 {
		t.Fatal("the stream ended before the rules were changed")
	}
	shutdown()

	versions := make([]oracle.Rule, 0, len(lives))
	for _, l := range lives {
		versions = append(versions, *l)
	}
	policies := oracle.Policies{DropStale: true, DropDuplicates: true}
	report, err := oracle.Check(versions, policies.Kept(g.Replay()), fires(t, log))
	if err != nil {
		t.Fatal(err)
	}
	if !report.Clean() || report.Expected < 10_000 {
		t.Errorf("%+v", report)
	}
	stats := e.Stats()
	if stats.Ticks != ticks || stats.Stale == 0 || stats.Duplicates == 0 || stats.Malformed != 0 || log.Stats().FireNoErrors != 0 || stats.WildcardOverflow != 0 {
		t.Errorf("%+v", stats)
	}
	t.Logf("%d firings, stats %+v", report.Got, stats)
}

// noLog lets allocation tests leave out the chunks of the log.
type noLog struct{ *firelog.Log }

func (noLog) Append(*domain.FiringBatch, int64) {}

func TestTickPathDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	feed := make([]byte, 0, 1000*flood.MaxMessage)
	symbols := []string{"AAPL", "MSFT", "A-SYMBOL-LONGER-THAN-16", "BTC/USD", "EUR/USD"}
	for n := range 1000 {
		feed = append(feed, price(symbols[n%5], n, 99+2*float64(n/5%2))+"\n"...)
	}
	pairs := make([]*domain.Rule, len(symbols)) // not all on the shard of the other symbol
	for i, symbol := range symbols {
		pairs[i] = every("pair "+symbol, symbol, 0)
		pairs[i].Pair = &domain.PairSpec{OtherSymbol: symbols[0]}
	}
	e, shutdown := start(t, testSettings(), noLog{firelog.New(firelog.Config{})}, append(pairs, every("r", "*", 100))...)
	if _, err := e.CreateRules(t.Context(), nil); err != nil { // the engine is up
		t.Fatal(err)
	}
	c := e.newConnection(new(notices))
	framer := framing.NDJSON().NewFramer(io.Discard)
	once := func() {
		if _, err := c.consume(framer, feed, 1); err != nil {
			t.Fatal(err)
		}
	}
	once() // creates the symbols and the prefixes; batches must not need a warm-up
	if n := testing.AllocsPerRun(200, once); n != 0 {
		t.Errorf("%v allocations per read, want 0", n)
	}
	shutdown()
	if s := e.Stats(); s.Firings == 0 || s.ForeignTicks == 0 {
		t.Errorf("part of the path was not measured: %+v", s)
	}
}

func TestQuantileErrorIsBounded(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 0))
	for range 200 {
		values := make([]int64, 1+rng.IntN(500))
		var a, b, merged HDR
		for i := range values {
			values[i] = rng.Int64() >> rng.IntN(63)
			if i%2 == 0 {
				a.Record(values[i])
			} else {
				b.Record(values[i])
			}
		}
		merged.Merge(&a)
		merged.Merge(&b)
		slices.SortFunc(values, cmp.Compare[int64])
		for _, q := range []float64{0, 0.5, 0.99, 1} {
			exact := values[max(int(float64(len(values))*q+0.999999), 1)-1]
			if got := merged.Quantile(q); got < exact || got-exact > exact/16 {
				t.Fatalf("quantile %v of %d values is %d, want %d to %d", q, len(values), got, exact, exact+exact/16)
			}
		}
	}
}

// BenchmarkEngine measures ndjson bytes to journal on one connection. A tenth of the
// 1,000 rules is within reach of the prices.
func BenchmarkEngine(b *testing.B) {
	for _, symbols := range []int{1000, 1} {
		b.Run(fmt.Sprintf("symbols=%d", symbols), func(b *testing.B) {
			const corpusTicks = 200_000
			g := flood.New(flood.Config{Seed: 1, Symbols: symbols, Ticks: corpusTicks, GapProb: 0.001, TSStep: time.Millisecond})
			corpus := make([]byte, corpusTicks*flood.MaxMessage)
			n, done := g.Fill(corpus)
			if !done {
				b.Fatal("the corpus does not fit")
			}
			corpus = corpus[:n]
			rules := make([]*domain.Rule, 1000)
			for i := range rules {
				s := &g.Symbols()[i%symbols]
				step := flood.Steps + i
				if i%10 == 0 {
					step = 450 + i/10
				}
				rules[i] = every(fmt.Sprintf("r%d", i), s.Name, s.Price(step))
			}
			s := testSettings()
			s.ReadBuffer = 512 << 10
			e, shutdown := start(b, s, firelog.New(firelog.Config{}), rules...)
			if _, err := e.CreateRules(b.Context(), nil); err != nil { // the rules are loaded
				b.Fatal(err)
			}

			// Whole rounds of the corpus and a part that ends on a message.
			tail := 0
			for range b.N % corpusTicks {
				tail += bytes.IndexByte(corpus[tail:], '\n') + 1
			}
			left, at := b.N/corpusTicks*len(corpus)+tail, 0
			fill := func(dst []byte) (int, bool) {
				n := copy(dst[:min(len(dst), left)], corpus[at:])
				at = (at + n) % len(corpus)
				left -= n
				return n, left == 0
			}
			conn, err := inproc.New(fill).Open(b.Context())
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(corpus) / corpusTicks))
			b.ReportAllocs()
			b.ResetTimer()
			ingest(b, e, conn)
			shutdown()
			b.StopTimer()
			stats := e.Stats()
			if stats.Ticks != uint64(b.N) {
				b.Fatalf("%d ticks, want %d", stats.Ticks, b.N)
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "ticks/s")
			b.ReportMetric(float64(stats.Firings)/float64(b.N), "firings/op")
		})
	}
}
