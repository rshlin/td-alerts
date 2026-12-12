package repository

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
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
