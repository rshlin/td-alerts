package repository

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/platform/sqlite"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

var _ service.Store = (*Store)(nil)

// TestCommitForgetSurvivesRestart commits a step, forgets one symbol in a later
// step, and checks what is on disk after reopening the file as a restart would.
func TestCommitForgetSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "db")
	ts := time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC)
	open := func() *sqlite.DB {
		t.Helper()
		db, err := sqlite.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	commit := func(step domain.Step) {
		t.Helper()
		db := open()
		defer func() { _ = db.Close() }()
		if err := NewStore(db.Write).Commit(ctx, step); err != nil {
			t.Fatal(err)
		}
	}
	count := func(table, where string) (n int) {
		t.Helper()
		db := open()
		defer func() { _ = db.Close() }()
		if err := db.Read.QueryRow(`SELECT count(*) FROM ` + table + ` WHERE ` + where).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	db := open()
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES ('r1', 'u1', 'n', '["EUR/USD"]', '{}', 'stream', 0)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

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
		"rule_state":   "rule_id = 'r1' AND active = 1",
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

// TestLoadReturnsWhatCommitWrote reads back stream rules only, their states
// with held frames, last ticks, and bars oldest first per series.
func TestLoadReturnsWhatCommitWrote(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES
		('s1', 'u1', 'n', '["EVAL:A","BTC/USD"]', '{"left":{"price":{}},"op":"gt","right":{"value":1}}', 'stream', 5),
		('d1', 'u1', 'n', '["AAPL"]', '{}', 'daily', 1)`); err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 12, 15, 0, 30, 0, time.UTC)
	held := condition.Frame{"price": condition.Of(1.5), "rsi": {}}
	bar := func(sym, iv string, min int) domain.Candle {
		return domain.Candle{Symbol: sym, Interval: iv, Bar: indicator.Bar{Start: ts.Truncate(time.Minute).Add(time.Duration(min) * time.Minute), Open: 1, High: 2, Low: 0.5, Close: float64(min)}}
	}
	store := NewStore(db.Write)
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

// TestCommitTrimsBarsOfClosingSeries keeps MaxRetention closed bars and the open
// one of a series that closed a bar in the step, and leaves other series alone.
func TestCommitTrimsBarsOfClosingSeries(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	series := func(sym string, from, n int) []domain.Candle {
		var out []domain.Candle
		for i := from; i < from+n; i++ {
			out = append(out, domain.Candle{Symbol: sym, Interval: "1min", Bar: indicator.Bar{Start: start.Add(time.Duration(i) * time.Minute), Close: float64(i)}})
		}
		return out
	}
	store := NewStore(db.Write)
	if err := store.Commit(ctx, domain.Step{Bars: series("EVAL:A", 0, domain.MaxRetention+3)}); err != nil {
		t.Fatal(err)
	}
	// Another series over the bound, not in the step, stays as it is.
	if _, err := db.Write.Exec(`WITH RECURSIVE i(n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM i WHERE n < ?)
		INSERT INTO bars SELECT 'EVAL:B', '1min', n, 0, 0, 0, 0 FROM i`, domain.MaxRetention+2); err != nil {
		t.Fatal(err)
	}
	if err := store.Commit(ctx, domain.Step{Bars: series("EVAL:A", domain.MaxRetention+3, 2)}); err != nil {
		t.Fatal(err)
	}
	var n int
	var oldest int64
	if err := db.Read.QueryRow(`SELECT count(*), min(start) FROM bars WHERE symbol = 'EVAL:A'`).Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	if n != domain.MaxRetention+1 || oldest != start.Add(4*time.Minute).UnixNano() {
		t.Fatalf("EVAL:A keeps %d bars from %v, want %d from minute 4", n, time.Unix(0, oldest).UTC(), domain.MaxRetention+1)
	}
	if err := db.Read.QueryRow(`SELECT count(*) FROM bars WHERE symbol = 'EVAL:B'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != domain.MaxRetention+3 {
		t.Fatalf("EVAL:B keeps %d bars, want all %d", n, domain.MaxRetention+3)
	}
}

// TestCommitRewriteReplacesTheSeries: a warm-up step deletes every stored bar of
// the series first (another grid, or bars the API replaced), then writes the
// new history; other series of the symbol stay.
func TestCommitRewriteReplacesTheSeries(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	hour := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	bar := func(iv string, start time.Time, c float64) domain.Candle {
		return domain.Candle{Symbol: "AAPL", Interval: iv, Bar: indicator.Bar{Start: start, Close: c}}
	}
	store := NewStore(db.Write)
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
	rows, err := db.Read.Query(`SELECT interval, start, close FROM bars ORDER BY interval, start`)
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
	want := []string{"1h 09:30 10", "1h 10:30 20", "1min 09:00 3"}
	if !slices.Equal(got, want) {
		t.Fatalf("bars %v, want %v", got, want)
	}
}
