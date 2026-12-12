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
	cluster "td-alerts/app/cluster/service"
	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/news/domain"
	newspg "td-alerts/app/news/repository/postgres"
	"td-alerts/app/news/service"
	"td-alerts/app/news/worker"
	"td-alerts/app/platform/postgres/pgtest"
	rulesdomain "td-alerts/app/rules/domain"
)

var created = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func insertRule(t *testing.T, db *sql.DB, id, symbols string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES ($1, 'u1', 'n', $2, $3, $4, $5)`,
		id, symbols, `{"news":{}}`, string(rulesdomain.ClassDaily), created.UnixNano()); err != nil {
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

// newsRows lists a symbol's news rows as "rule/id/baseline".
func newsRows(t *testing.T, db *sql.DB, symbol string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT rule_id, id, baseline FROM news WHERE symbol = $1 ORDER BY rule_id, id`, symbol)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var rule, id string
		var baseline bool
		if err := rows.Scan(&rule, &id, &baseline); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s/%s/%t", rule, id, baseline))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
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

func step(rule string, symbols ...string) domain.Commit {
	var c domain.Commit
	for _, s := range symbols {
		c.Alerts = append(c.Alerts, alerts.Alert{ID: rule + "-" + s, UserID: "u1", RuleID: rule, Symbol: s,
			TriggeredAt: created, DetectedAt: created, Values: map[condition.OperandKey]float64{}, Text: map[string]string{"news_id": "n2"}})
		c.Baselines = append(c.Baselines, domain.Baseline{RuleID: rule, Symbol: s, IDs: []string{"n0"}})
		c.Seen = append(c.Seen, domain.Mark{RuleID: rule, Symbol: s, ID: "n1"}, domain.Mark{RuleID: rule, Symbol: s, ID: "n2"})
	}
	return c
}

// A fenced commit leaves the moved symbol's news rows unchanged and writes no alert of it, writes the
// owned symbol's rows, and reports the moved symbol in ErrFenced.
func TestFencedCommitLeavesNewsRowsUnchanged(t *testing.T) {
	write, read, _ := pgtest.Open(t)
	insertRule(t, write, "r1", `["AAPL","MSFT"]`)
	before := domain.Commit{
		Baselines: []domain.Baseline{{RuleID: "r1", Symbol: "MSFT", IDs: []string{"n1"}}},
	}
	if err := newspg.NewStore(write, read).Commit(t.Context(), before); err != nil {
		t.Fatal(err)
	}
	msft := newsRows(t, read, "MSFT")

	f := &notOwning{symbols: []string{"MSFT"}}
	err := newspg.NewStore(write, read, newspg.WithFence(f.fence)).Commit(t.Context(), step("r1", "AAPL", "MSFT"))
	var fenced clusterdomain.ErrFenced
	if !errors.As(err, &fenced) || !slices.Equal(fenced.Symbols, []string{"MSFT"}) {
		t.Fatalf("err = %v, want ErrFenced{MSFT}", err)
	}
	if want := [][]string{{"AAPL", "MSFT"}}; !slices.EqualFunc(f.asked, want, slices.Equal) {
		t.Errorf("fence asked %v, want %v", f.asked, want)
	}
	if got := newsRows(t, read, "MSFT"); !slices.Equal(got, msft) {
		t.Errorf("MSFT rows %v, want them unchanged %v", got, msft)
	}
	if n := count(t, read, `SELECT count(*) FROM alerts WHERE symbol = 'MSFT'`); n != 0 {
		t.Errorf("%d MSFT alerts, want none", n)
	}
	if want := []string{"r1//true", "r1/n0/true", "r1/n1/false", "r1/n2/false"}; !slices.Equal(newsRows(t, read, "AAPL"), want) {
		t.Errorf("AAPL rows %v, want %v", newsRows(t, read, "AAPL"), want)
	}
	if n := count(t, read, `SELECT count(*) FROM alerts WHERE symbol = 'AAPL'`); n != 1 {
		t.Errorf("%d AAPL alerts, want 1", n)
	}
}

// A fence that fails fails the commit, which writes nothing.
func TestFenceErrorWritesNothing(t *testing.T) {
	write, read, _ := pgtest.Open(t)
	insertRule(t, write, "r1", `["AAPL"]`)
	store := newspg.NewStore(write, read, newspg.WithFence((&notOwning{err: errors.New("db down")}).fence))
	err := store.Commit(t.Context(), step("r1", "AAPL"))
	var fenced clusterdomain.ErrFenced
	if err == nil || errors.As(err, &fenced) {
		t.Fatalf("err = %v, want a plain error", err)
	}
	if n := count(t, read, `SELECT count(*) FROM news`) + count(t, read, `SELECT count(*) FROM alerts`); n != 0 {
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

// countingReleases lists one fresh English release per symbol and counts the lists per symbol.
type countingReleases struct {
	mu    sync.Mutex
	lists map[string]int
}

func (c *countingReleases) PressReleases(_ context.Context, q marketdata.PressReleaseQuery) ([]marketdata.PressRelease, error) {
	c.mu.Lock()
	c.lists[q.Symbol]++
	c.mu.Unlock()
	return []marketdata.PressRelease{{ID: "n-" + q.Symbol, Title: "t", Time: created.Add(time.Hour), Languages: []string{"en"}}}, nil
}

// Two instances on one database, each owning half of the symbols, check each (rule, symbol) once:
// one list and one alert per symbol, every baseline taken.
func TestTwoCheckersCheckEachSymbolOnce(t *testing.T) {
	write, read, _ := pgtest.Open(t)
	symbols := []string{"AAPL", "MSFT", "NVDA", "TSLA"}
	insertRule(t, write, "r1", `["AAPL","MSFT","NVDA","TSLA"]`)
	insertRule(t, write, "r2", `["AAPL","TSLA"]`)
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	src := &countingReleases{lists: map[string]int{}}
	var mu sync.Mutex
	n := 0
	newID := func() string { mu.Lock(); defer mu.Unlock(); n++; return fmt.Sprintf("a%d", n) }
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	for _, own := range []split{{"AAPL": true, "NVDA": true}, {"MSFT": true, "TSLA": true}} {
		store := newspg.NewStore(write, read, newspg.WithFence(own.fence))
		checker := service.NewChecker(src, nil, store, condition.NewParser(cat), service.Paging{PageSize: 100, MaxPages: 1},
			func() time.Time { return created.Add(2 * time.Hour) }, newID)
		w := worker.New(checker, worker.DefaultConfig(), time.Now, slog.New(slog.DiscardHandler), worker.WithOwnership(own))
		wg.Go(func() { _ = w.Run(ctx) })
	}
	deadline := time.Now().Add(10 * time.Second)
	for count(t, read, `SELECT count(*) FROM news WHERE id = ''`) < 6 {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for 6 baselines")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	wg.Wait()

	for _, sym := range symbols {
		if src.lists[sym] != 1 {
			t.Errorf("%s listed %d times, want once", sym, src.lists[sym])
		}
	}
	for _, rs := range [][2]string{{"r1", "AAPL"}, {"r1", "MSFT"}, {"r1", "NVDA"}, {"r1", "TSLA"}, {"r2", "AAPL"}, {"r2", "TSLA"}} {
		if got := count(t, read, `SELECT count(*) FROM alerts WHERE rule_id = $1 AND symbol = $2`, rs[0], rs[1]); got != 1 {
			t.Errorf("%s on %s: %d alerts, want 1", rs[0], rs[1], got)
		}
	}
}
