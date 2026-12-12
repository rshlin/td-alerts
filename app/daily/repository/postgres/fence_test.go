package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	alerts "td-alerts/app/alerts/domain"
	clusterdomain "td-alerts/app/cluster/domain"
	clusterpg "td-alerts/app/cluster/repository/postgres"
	cluster "td-alerts/app/cluster/service"
	"td-alerts/app/condition"
	"td-alerts/app/daily/domain"
	dailypg "td-alerts/app/daily/repository/postgres"
	"td-alerts/app/daily/service"
	"td-alerts/app/daily/worker"
	"td-alerts/app/indicator"
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/platform/postgres/pgtest"
	rulesdomain "td-alerts/app/rules/domain"
)

var day0 = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

const priceAbove10 = `{"left":{"price":{}},"op":"gt","right":{"value":10}}`

func insertRule(t *testing.T, db *sql.DB, id, symbols string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES ($1, 'u1', 'n', $2, $3, $4, 1)`,
		id, symbols, priceAbove10, string(rulesdomain.ClassDaily)); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, db *sql.DB, query string, args ...any) (n int) {
	t.Helper()
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func cursor(t *testing.T, db *sql.DB, rule, symbol string) string {
	t.Helper()
	var d string
	if err := db.QueryRow(`SELECT candle_date FROM daily_cursors WHERE rule_id = $1 AND symbol = $2`, rule, symbol).Scan(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

// notOwning is a fence that reports the given symbols not owned; it records what it was asked and
// proves it runs inside the commit's transaction.
type notOwning struct {
	symbols []string
	asked   [][]string
	err     error
}

func (f *notOwning) fence(ctx context.Context, tx *sql.Tx, symbols []string) ([]string, error) {
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
		return nil, err
	}
	f.asked = append(f.asked, slices.Clone(symbols))
	if f.err != nil {
		return nil, f.err
	}
	var out []string
	for _, s := range symbols {
		if slices.Contains(f.symbols, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func pass(rule string, date time.Time, symbols ...string) domain.Commit {
	var c domain.Commit
	for _, s := range symbols {
		c.Alerts = append(c.Alerts, alerts.Alert{ID: rule + "-" + s, UserID: "u1", RuleID: rule, Symbol: s,
			TriggeredAt: date, DetectedAt: date, Values: map[condition.OperandKey]float64{"price": 11}})
		c.States = append(c.States, rulesdomain.RuleState{RuleID: rule, Symbol: s, Active: true})
		c.Cursors = append(c.Cursors, domain.Cursor{RuleID: rule, Symbol: s, Date: date})
	}
	return c
}

// A fenced commit leaves the cursor, the state and the alerts of the moved symbol unchanged, writes
// the owned symbol's rows, and reports the moved symbol in ErrFenced.
func TestFencedCommitLeavesTheCursorUnchanged(t *testing.T) {
	write, read, _ := pgtest.Open(t)
	insertRule(t, write, "r1", `["AAPL","MSFT"]`)
	f := &notOwning{symbols: []string{"MSFT"}}
	store := dailypg.NewStore(write, read, dailypg.WithFence(f.fence))
	plain := dailypg.NewStore(write, read)
	if err := plain.Commit(t.Context(), domain.Commit{Cursors: []domain.Cursor{{RuleID: "r1", Symbol: "MSFT", Date: day0}}}); err != nil {
		t.Fatal(err)
	}

	err := store.Commit(t.Context(), pass("r1", day0.AddDate(0, 0, 1), "AAPL", "MSFT"))
	var fenced clusterdomain.ErrFenced
	if !errors.As(err, &fenced) || !slices.Equal(fenced.Symbols, []string{"MSFT"}) {
		t.Fatalf("err = %v, want ErrFenced{MSFT}", err)
	}
	if want := [][]string{{"AAPL", "MSFT"}}; !slices.EqualFunc(f.asked, want, slices.Equal) {
		t.Errorf("fence asked %v, want %v", f.asked, want)
	}
	if got := cursor(t, read, "r1", "MSFT"); got != "2026-11-02" {
		t.Errorf("MSFT cursor %s, want it unchanged at 2026-11-02", got)
	}
	if n := count(t, read, `SELECT count(*) FROM alerts WHERE symbol = 'MSFT'`) + count(t, read, `SELECT count(*) FROM rule_state WHERE symbol = 'MSFT'`); n != 0 {
		t.Errorf("%d MSFT alert/state rows, want none", n)
	}
	if got := cursor(t, read, "r1", "AAPL"); got != "2026-11-03" {
		t.Errorf("AAPL cursor %s, want 2026-11-03", got)
	}
	if n := count(t, read, `SELECT count(*) FROM alerts WHERE symbol = 'AAPL'`) + count(t, read, `SELECT count(*) FROM rule_state WHERE symbol = 'AAPL'`); n != 2 {
		t.Errorf("%d AAPL alert/state rows, want 2", n)
	}
}

// With the cluster's own fence, a commit of a symbol whose lease another instance holds, or whose
// lease of ours has expired, leaves its cursor unchanged; the symbol leased to us is written.
func TestLeaseFenceLeavesTheCursorUnchanged(t *testing.T) {
	write, read, _ := pgtest.Open(t)
	insertRule(t, write, "r1", `["AAPL","MSFT","NVDA"]`)
	if _, err := write.Exec(`INSERT INTO symbol_leases (symbol, owner, expires_at) VALUES
		('AAPL', 'me', (extract(epoch from clock_timestamp()) * 1e9)::bigint + 60e9),
		('MSFT', 'other', (extract(epoch from clock_timestamp()) * 1e9)::bigint + 60e9),
		('NVDA', 'me', (extract(epoch from clock_timestamp()) * 1e9)::bigint - 1)`); err != nil {
		t.Fatal(err)
	}
	store := dailypg.NewStore(write, read, dailypg.WithFence(clusterpg.FenceFor("me")))
	err := store.Commit(t.Context(), pass("r1", day0, "AAPL", "MSFT", "NVDA"))
	var fenced clusterdomain.ErrFenced
	if !errors.As(err, &fenced) || !slices.Equal(fenced.Symbols, []string{"MSFT", "NVDA"}) {
		t.Fatalf("err = %v, want ErrFenced{MSFT, NVDA}", err)
	}
	if n := count(t, read, `SELECT count(*) FROM daily_cursors WHERE symbol <> 'AAPL'`) + count(t, read, `SELECT count(*) FROM alerts WHERE symbol <> 'AAPL'`); n != 0 {
		t.Errorf("%d rows of fenced symbols written", n)
	}
	if got := cursor(t, read, "r1", "AAPL"); got != "2026-11-02" {
		t.Errorf("AAPL cursor %s, want 2026-11-02", got)
	}
}

// A fence that fails fails the commit, which writes nothing.
func TestFenceErrorWritesNothing(t *testing.T) {
	write, read, _ := pgtest.Open(t)
	insertRule(t, write, "r1", `["AAPL"]`)
	store := dailypg.NewStore(write, read, dailypg.WithFence((&notOwning{err: errors.New("db down")}).fence))
	err := store.Commit(t.Context(), pass("r1", day0, "AAPL"))
	var fenced clusterdomain.ErrFenced
	if err == nil || errors.As(err, &fenced) {
		t.Fatalf("err = %v, want a plain error", err)
	}
	if n := count(t, read, `SELECT count(*) FROM daily_cursors`) + count(t, read, `SELECT count(*) FROM alerts`); n != 0 {
		t.Errorf("%d rows written", n)
	}
}

// split is an ownership of a fixed symbol set; it never changes.
type split map[string]bool

func (s split) Owns(symbol string) bool        { return s[symbol] }
func (s split) Changes() <-chan cluster.Change { return nil }
func (s split) fence(_ context.Context, _ *sql.Tx, symbols []string) ([]string, error) {
	var out []string
	for _, sym := range symbols {
		if !s[sym] {
			out = append(out, sym)
		}
	}
	return out, nil
}

// countingSource serves the same rising closes for every symbol and counts loads per symbol.
type countingSource struct {
	mu    sync.Mutex
	loads map[string]int
}

func (c *countingSource) Frames(_ context.Context, symbol string, _ []condition.OperandKey, days int, _ mddomain.Priority) ([]marketdata.DailyFrame, error) {
	c.mu.Lock()
	c.loads[symbol]++
	c.mu.Unlock()
	var out []marketdata.DailyFrame
	for i, p := range []float64{5, 9, 11} {
		out = append(out, marketdata.DailyFrame{Date: day0.AddDate(0, 0, i), Frame: condition.Frame{"price": condition.Of(p)}})
	}
	return out[max(0, len(out)-days):], nil
}

func (c *countingSource) Expires(string) time.Time { return time.Now().Add(time.Hour) }

// Two instances on one database, each owning half of the symbols, check each (rule, symbol) once:
// one load and one alert per symbol, every cursor written.
func TestTwoCheckersCheckEachSymbolOnce(t *testing.T) {
	write, read, _ := pgtest.Open(t)
	symbols := []string{"AAPL", "MSFT", "NVDA", "TSLA"}
	insertRule(t, write, "r1", `["AAPL","MSFT","NVDA","TSLA"]`)
	insertRule(t, write, "r2", `["AAPL","TSLA"]`)
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	src := &countingSource{loads: map[string]int{}}
	var mu sync.Mutex
	n := 0
	newID := func() string { mu.Lock(); defer mu.Unlock(); n++; return fmt.Sprintf("a%d", n) }
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for _, own := range []split{{"AAPL": true, "NVDA": true}, {"MSFT": true, "TSLA": true}} {
		store := dailypg.NewStore(write, read, dailypg.WithFence(own.fence))
		checker := service.NewChecker(src, store, condition.NewParser(cat), time.Now, newID)
		w := worker.New(checker, worker.DefaultConfig(), time.Now, slog.New(slog.DiscardHandler), worker.WithOwnership(own))
		wg.Go(func() { _ = w.Run(ctx) })
	}
	deadline := time.Now().Add(10 * time.Second)
	for count(t, read, `SELECT count(*) FROM daily_cursors`) < 6 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for 6 cursors")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	wg.Wait()

	for _, sym := range symbols {
		if src.loads[sym] != 1 {
			t.Errorf("%s loaded %d times, want once", sym, src.loads[sym])
		}
	}
	for _, rs := range [][2]string{{"r1", "AAPL"}, {"r1", "MSFT"}, {"r1", "NVDA"}, {"r1", "TSLA"}, {"r2", "AAPL"}, {"r2", "TSLA"}} {
		if got := count(t, read, `SELECT count(*) FROM alerts WHERE rule_id = $1 AND symbol = $2`, rs[0], rs[1]); got != 1 {
			t.Errorf("%s on %s: %d alerts, want 1", rs[0], rs[1], got)
		}
	}
}
