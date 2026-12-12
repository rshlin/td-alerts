// Package repotest holds the contract tests every stream store adapter passes.
// Test support only: import it from _test.go files.
package repotest

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	cluster "td-alerts/app/cluster/domain"
	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

// Opener opens a fresh migrated database. reopen closes it and opens the same
// database again, as a restart does.
type Opener func(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB))

// Store is what the contract exercises: the service's Store port.
type Store interface {
	Commit(ctx context.Context, step domain.Step) error
	Load(ctx context.Context) (service.Snapshot, error)
	LoadSymbol(ctx context.Context, symbol string) (service.Snapshot, error)
}

// Adapter is the adapter under test.
type Adapter struct {
	NewStore func(db *sql.DB) Store
	// Rebind turns the ? placeholders of test-only raw SQL into the adapter's own.
	Rebind func(query string) string
}

// Run runs the contract against the adapter.
func Run(t *testing.T, open Opener, a Adapter) {
	t.Run("CommitForgetSurvivesRestart", func(t *testing.T) { testCommitForgetSurvivesRestart(t, open, a) })
	t.Run("LoadReturnsWhatCommitWrote", func(t *testing.T) { testLoadReturnsWhatCommitWrote(t, open, a) })
	t.Run("LoadSymbolReadsOneShard", func(t *testing.T) { testLoadSymbolReadsOneShard(t, open, a) })
	t.Run("CommitTrimsBarsOfClosingSeries", func(t *testing.T) { testCommitTrimsBarsOfClosingSeries(t, open, a) })
	t.Run("CommitRewriteReplacesTheSeries", func(t *testing.T) { testCommitRewriteReplacesTheSeries(t, open, a) })
	t.Run("TrimKeepsNewestN", func(t *testing.T) { testTrimKeepsNewestN(t, open, a) })
}

// testCommitForgetSurvivesRestart commits a step, forgets one symbol in a later
// step, and checks what is stored after reopening the database as a restart would.
func testCommitForgetSurvivesRestart(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	ts := time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC)
	write, read, reopen := open(t)
	restart := func() {
		t.Helper()
		write, read = reopen()
	}
	commit := func(step domain.Step) {
		t.Helper()
		if err := a.NewStore(write).Commit(ctx, step); err != nil {
			t.Fatal(err)
		}
		restart()
	}
	count := func(table, where string) (n int) {
		t.Helper()
		if err := read.QueryRow(`SELECT count(*) FROM ` + table + ` WHERE ` + where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	if _, err := write.Exec(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at)
		VALUES ('r1', 'u1', 'n', '["EUR/USD"]', '{}', 'stream', 0)`); err != nil {
		t.Fatal(err)
	}
	restart()

	commit(domain.Step{
		Alerts:     []alerts.Alert{{ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "EUR/USD", TriggeredAt: ts, DetectedAt: ts}},
		RuleStates: []rules.RuleState{{RuleID: "r1", Symbol: "EUR/USD", Active: true}},
		Symbols: []domain.SymbolState{
			{Symbol: "EUR/USD", LastTick: ts, LastPrice: 1.0852},
			{Symbol: "BTC/USD", LastTick: ts, LastPrice: 90000},
		},
		Bars: []domain.Candle{{Symbol: "EUR/USD", Interval: "1min",
			Bar: indicator.Bar{Start: ts.Truncate(time.Minute), Open: 1, High: 2, Low: 0.5, Close: 1.5}}},
	})
	for table, where := range map[string]string{
		"alerts":       "alert_id = 'a1'",
		"rule_state":   "rule_id = 'r1' AND active = TRUE",
		"symbol_state": "symbol = 'EUR/USD' AND last_price = 1.0852",
		"bars":         "symbol = 'EUR/USD' AND close = 1.5",
	} {
		if n := count(table, where); n != 1 {
			t.Errorf("%s: %d rows where %s, want 1", table, n, where)
		}
	}

	commit(domain.Step{Forget: []string{"EUR/USD"}})
	if n := count("symbol_state", "symbol = 'EUR/USD'"); n != 0 {
		t.Errorf("forgotten tick is back after restart: %d rows", n)
	}
	if n := count("symbol_state", "symbol = 'BTC/USD'"); n != 1 {
		t.Errorf("other symbol lost: %d rows", n)
	}

	// Evict drops the symbol's tick and every bar before the step's own rows, so a
	// symbol evicted and recreated in one step keeps only its new rows.
	bar := func(min int, c float64) domain.Candle {
		return domain.Candle{Symbol: "EVAL:X", Interval: "1min", Bar: indicator.Bar{Start: ts.Truncate(time.Minute).Add(time.Duration(min) * time.Minute), Close: c}}
	}
	commit(domain.Step{Symbols: []domain.SymbolState{{Symbol: "EVAL:X", LastTick: ts, LastPrice: 1}}, Bars: []domain.Candle{bar(0, 1), bar(1, 1)}})
	commit(domain.Step{Evict: []string{"EVAL:X", "EUR/USD"}, Bars: []domain.Candle{bar(5, 2)},
		Symbols: []domain.SymbolState{{Symbol: "EVAL:X", LastTick: ts, LastPrice: 2}}})
	for _, c := range []struct {
		table, where string
		want         int
	}{
		{"bars", "symbol = 'EVAL:X'", 1},
		{"bars", "symbol = 'EVAL:X' AND close = 2", 1},
		{"symbol_state", "symbol = 'EVAL:X' AND last_price = 2", 1},
		{"bars", "symbol = 'EUR/USD'", 0},
	} {
		if n := count(c.table, c.where); n != c.want {
			t.Errorf("%s where %s: %d rows, want %d", c.table, c.where, n, c.want)
		}
	}
}

// testLoadReturnsWhatCommitWrote reads back stream rules only, their states
// with held frames, last ticks, and bars oldest first per series.
func testLoadReturnsWhatCommitWrote(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	write, _, _ := open(t)
	if _, err := write.Exec(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES
		('s1', 'u1', 'n', '["EVAL:A","BTC/USD"]', '{"left":{"price":{}},"op":"gt","right":{"value":1}}', 'stream', 5),
		('d1', 'u1', 'n', '["AAPL"]', '{}', 'daily', 1)`); err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 12, 15, 0, 30, 0, time.UTC)
	held := condition.Frame{"price": condition.Of(1.5), "rsi": {}}
	bar := func(sym, iv string, min int) domain.Candle {
		return domain.Candle{Symbol: sym, Interval: iv, Bar: indicator.Bar{Start: ts.Truncate(time.Minute).Add(time.Duration(min) * time.Minute), Open: 1, High: 2, Low: 0.5, Close: float64(min)}}
	}
	store := a.NewStore(write)
	if err := store.Commit(ctx, domain.Step{
		RuleStates: []rules.RuleState{{RuleID: "s1", Symbol: "EVAL:A", Active: true}, {RuleID: "s1", Symbol: "BTC/USD", Held: held},
			{RuleID: "d1", Symbol: "AAPL", Active: true}},
		Symbols: []domain.SymbolState{{Symbol: "EVAL:A", LastTick: ts, LastPrice: 2}},
		Bars:    []domain.Candle{bar("EVAL:A", "5min", 0), bar("EVAL:A", "1min", 2), bar("EVAL:A", "1min", 0), bar("EVAL:A", "1min", 1)},
	}); err != nil {
		t.Fatal(err)
	}
	snap, err := store.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Rules) != 1 || snap.Rules[0].ID != "s1" || len(snap.Rules[0].Symbols) != 2 || !snap.Rules[0].CreatedAt.Equal(time.Unix(0, 5)) {
		t.Fatalf("rules %+v, want only the stream rule s1", snap.Rules)
	}
	if len(snap.States) != 2 {
		t.Fatalf("states %+v, want the two of s1", snap.States)
	}
	for _, st := range snap.States {
		switch st.Symbol {
		case "EVAL:A":
			if !st.Active || st.Held != nil {
				t.Errorf("EVAL:A state %+v", st)
			}
		case "BTC/USD":
			if st.Active || len(st.Held) != 2 || st.Held["price"] != condition.Of(1.5) || st.Held["rsi"].State != condition.Unknown {
				t.Errorf("BTC/USD state %+v, want held %v", st, held)
			}
		}
	}
	if len(snap.Symbols) != 1 || !snap.Symbols[0].LastTick.Equal(ts) || snap.Symbols[0].LastPrice != 2 {
		t.Fatalf("symbols %+v", snap.Symbols)
	}
	var got []string
	for _, c := range snap.Bars {
		got = append(got, fmt.Sprintf("%s %s %v", c.Symbol, c.Interval, c.Bar.Close))
	}
	if want := []string{"EVAL:A 1min 0", "EVAL:A 1min 1", "EVAL:A 1min 2", "EVAL:A 5min 0"}; !slices.Equal(got, want) {
		t.Fatalf("bars %v, want %v", got, want)
	}
}

// testLoadSymbolReadsOneShard reads the states, last ticks and bars of one
// live symbol, or of every EVAL: symbol for the EVAL shard, and nothing else.
func testLoadSymbolReadsOneShard(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	write, _, _ := open(t)
	if _, err := write.Exec(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES
		('s1', 'u1', 'n', '["EVAL:A","EVAL:B","BTC/USD","ETH/USD"]', '{}', 'stream', 1),
		('d1', 'u1', 'n', '["BTC/USD"]', '{}', 'daily', 2)`); err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 12, 15, 0, 30, 0, time.UTC)
	syms := []string{"EVAL:A", "EVAL:B", "BTC/USD", "ETH/USD", "XEVAL:C"}
	step := domain.Step{RuleStates: []rules.RuleState{{RuleID: "d1", Symbol: "BTC/USD", Active: true}}}
	for i, sym := range syms {
		step.Symbols = append(step.Symbols, domain.SymbolState{Symbol: sym, LastTick: ts, LastPrice: float64(i)})
		step.Bars = append(step.Bars, domain.Candle{Symbol: sym, Interval: "1min", Bar: indicator.Bar{Start: ts.Truncate(time.Minute), Close: float64(i)}})
		if sym != "XEVAL:C" {
			step.RuleStates = append(step.RuleStates, rules.RuleState{RuleID: "s1", Symbol: sym, Active: i%2 == 0})
		}
	}
	store := a.NewStore(write)
	if err := store.Commit(ctx, step); err != nil {
		t.Fatal(err)
	}
	describe := func(snap service.Snapshot) string {
		var parts []string
		for _, st := range snap.States {
			parts = append(parts, fmt.Sprintf("state %s@%s %v", st.RuleID, st.Symbol, st.Active))
		}
		for _, st := range snap.Symbols {
			parts = append(parts, fmt.Sprintf("tick %s %v", st.Symbol, st.LastPrice))
		}
		for _, c := range snap.Bars {
			parts = append(parts, fmt.Sprintf("bar %s %v", c.Symbol, c.Bar.Close))
		}
		slices.Sort(parts)
		return fmt.Sprint(parts, len(snap.Rules))
	}
	for _, c := range []struct{ shard, want string }{
		{"BTC/USD", "[bar BTC/USD 2 state s1@BTC/USD true tick BTC/USD 2] 0"},
		{cluster.EvalShard, "[bar EVAL:A 0 bar EVAL:B 1 state s1@EVAL:A true state s1@EVAL:B false tick EVAL:A 0 tick EVAL:B 1] 0"},
		{"EVAL:B", "[bar EVAL:A 0 bar EVAL:B 1 state s1@EVAL:A true state s1@EVAL:B false tick EVAL:A 0 tick EVAL:B 1] 0"},
		{"SOL/USD", "[] 0"},
	} {
		snap, err := store.LoadSymbol(ctx, c.shard)
		if err != nil {
			t.Fatal(err)
		}
		if got := describe(snap); got != c.want {
			t.Errorf("LoadSymbol(%s) = %s, want %s", c.shard, got, c.want)
		}
	}
}

// seedBars inserts n bars of (symbol, interval) with start 0..n-1 in one statement.
func seedBars(t *testing.T, db *sql.DB, a Adapter, symbol, interval string, n int) {
	t.Helper()
	if _, err := db.Exec(a.Rebind(`WITH RECURSIVE i(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM i WHERE n < ?)
		INSERT INTO bars (symbol, "interval", start, open, high, low, close) SELECT ?, ?, n, 0, 0, 0, 0 FROM i`),
		n-1, symbol, interval); err != nil {
		t.Fatal(err)
	}
}

// testCommitTrimsBarsOfClosingSeries keeps MaxRetention closed bars and the open
// one of a series that closed a bar in the step, and leaves other series alone.
func testCommitTrimsBarsOfClosingSeries(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	write, read, _ := open(t)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	series := func(sym string, from, n int) []domain.Candle {
		var out []domain.Candle
		for i := from; i < from+n; i++ {
			out = append(out, domain.Candle{Symbol: sym, Interval: "1min", Bar: indicator.Bar{Start: start.Add(time.Duration(i) * time.Minute), Close: float64(i)}})
		}
		return out
	}
	store := a.NewStore(write)
	if err := store.Commit(ctx, domain.Step{Bars: series("EVAL:A", 0, domain.MaxRetention+3)}); err != nil {
		t.Fatal(err)
	}
	// Another series over the bound, not in the step, stays as it is.
	seedBars(t, write, a, "EVAL:B", "1min", domain.MaxRetention+3)
	if err := store.Commit(ctx, domain.Step{Bars: series("EVAL:A", domain.MaxRetention+3, 2)}); err != nil {
		t.Fatal(err)
	}
	var n int
	var oldest int64
	if err := read.QueryRow(`SELECT count(*), min(start) FROM bars WHERE symbol = 'EVAL:A'`).Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	if n != domain.MaxRetention+1 || oldest != start.Add(4*time.Minute).UnixNano() {
		t.Fatalf("EVAL:A keeps %d bars from %v, want %d from minute 4", n, time.Unix(0, oldest).UTC(), domain.MaxRetention+1)
	}
	if err := read.QueryRow(`SELECT count(*) FROM bars WHERE symbol = 'EVAL:B'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != domain.MaxRetention+3 {
		t.Fatalf("EVAL:B keeps %d bars, want all %d", n, domain.MaxRetention+3)
	}
}

// testCommitRewriteReplacesTheSeries: a warm-up step deletes every stored bar of
// the series first (another grid, or bars the API replaced), then writes the
// new history; other series of the symbol stay.
func testCommitRewriteReplacesTheSeries(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	write, read, _ := open(t)
	hour := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	bar := func(iv string, start time.Time, c float64) domain.Candle {
		return domain.Candle{Symbol: "AAPL", Interval: iv, Bar: indicator.Bar{Start: start, Close: c}}
	}
	store := a.NewStore(write)
	if err := store.Commit(ctx, domain.Step{Bars: []domain.Candle{
		bar("1h", hour, 1), bar("1h", hour.Add(time.Hour), 2), bar("1min", hour, 3),
	}}); err != nil {
		t.Fatal(err)
	}
	half := hour.Add(30 * time.Minute)
	if err := store.Commit(ctx, domain.Step{
		Rewrite: []domain.SeriesKey{{Symbol: "AAPL", Interval: "1h"}},
		Bars:    []domain.Candle{bar("1h", half, 10), bar("1h", half.Add(time.Hour), 20)},
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := read.Query(`SELECT "interval", start, close FROM bars ORDER BY "interval", start`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []string
	for rows.Next() {
		var iv string
		var start int64
		var c float64
		if err := rows.Scan(&iv, &start, &c); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %g", iv, time.Unix(0, start).UTC().Format("15:04"), c))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []string{"1h 09:30 10", "1h 10:30 20", "1min 09:00 3"}
	if !slices.Equal(got, want) {
		t.Fatalf("bars %v, want %v", got, want)
	}
}

// testTrimKeepsNewestN: of two series of one symbol that both close a bar in the
// step, the long one keeps exactly its newest MaxRetention closed bars plus the
// open one, and the short one, of another interval, keeps all of its bars.
func testTrimKeepsNewestN(t *testing.T, open Opener, a Adapter) {
	ctx := context.Background()
	write, read, _ := open(t)
	long := domain.MaxRetention + 20
	seedBars(t, write, a, "EVAL:A", "1min", long)
	seedBars(t, write, a, "EVAL:A", "5min", 3)
	bar := func(iv string, start int) domain.Candle {
		return domain.Candle{Symbol: "EVAL:A", Interval: iv, Bar: indicator.Bar{Start: time.Unix(0, int64(start)).UTC(), Close: 1}}
	}
	if err := a.NewStore(write).Commit(ctx, domain.Step{Bars: []domain.Candle{
		bar("1min", long), bar("1min", long+1), bar("5min", 3), bar("5min", 4),
	}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		interval       string
		n              int
		oldest, newest int64
	}{
		{"1min", domain.MaxRetention + 1, int64(long + 1 - domain.MaxRetention), int64(long + 1)},
		{"5min", 5, 0, 4},
	} {
		var n int
		var oldest, newest int64
		if err := read.QueryRow(a.Rebind(`SELECT count(*), min(start), max(start) FROM bars WHERE symbol = 'EVAL:A' AND "interval" = ?`),
			c.interval).Scan(&n, &oldest, &newest); err != nil {
			t.Fatal(err)
		}
		if n != c.n || oldest != c.oldest || newest != c.newest {
			t.Errorf("%s keeps %d bars from %d to %d, want %d from %d to %d", c.interval, n, oldest, newest, c.n, c.oldest, c.newest)
		}
	}
}
