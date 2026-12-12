package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/daily/domain"
	"td-alerts/app/daily/service"
	"td-alerts/app/indicator"
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	rulesdomain "td-alerts/app/rules/domain"
)

// liveSource adds Expires to fakeSource.
type liveSource struct {
	*fakeSource
	expires time.Time
}

func (s liveSource) Expires(string) time.Time { return s.expires }

// memStore keeps progress and commits in memory.
type memStore struct {
	rules    []rulesdomain.Rule
	progress map[string]domain.Progress // by rule id + "/" + symbol
	commits  []domain.Commit
	fail     error
}

func (m *memStore) DailyRules(context.Context) ([]rulesdomain.Rule, error) { return m.rules, nil }

func (m *memStore) Progress(_ context.Context, symbol string, ids []string) (map[string]domain.Progress, error) {
	out := map[string]domain.Progress{}
	for _, id := range ids {
		if p, ok := m.progress[id+"/"+symbol]; ok {
			out[id] = p
		}
	}
	return out, nil
}

func (m *memStore) Commit(_ context.Context, c domain.Commit) error {
	if m.fail != nil {
		return m.fail
	}
	m.commits = append(m.commits, c)
	for _, s := range c.States {
		p := m.progress[s.RuleID+"/"+s.Symbol]
		p.Active = s.Active
		m.progress[s.RuleID+"/"+s.Symbol] = p
	}
	for _, cur := range c.Cursors {
		p := m.progress[cur.RuleID+"/"+cur.Symbol]
		p.Cursor = cur.Date
		m.progress[cur.RuleID+"/"+cur.Symbol] = p
	}
	return nil
}

func parser(t *testing.T) *condition.Parser {
	t.Helper()
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return condition.NewParser(cat)
}

// liveRule parses cond into a LiveRule of u1.
func liveRule(t *testing.T, c *service.Checker, id, cond string) service.LiveRule {
	t.Helper()
	store := &memStore{rules: []rulesdomain.Rule{{ID: id, UserID: "u1", Symbols: []string{"AAPL"}, Condition: json.RawMessage(cond)}}}
	rs, err := service.NewChecker(nil, store, parser(t), time.Now, nil).Rules(context.Background())
	if err != nil || len(rs["AAPL"]) != 1 {
		t.Fatalf("rules = %v, %v", rs, err)
	}
	return rs["AAPL"][0]
}

const above10 = `{"all":[{"left":{"price":{}},"op":"gt","right":{"value":10}},{"left":{"indicator":{"name":"sma","interval":"1day"}},"op":"gt","right":{"value":0}}]}`

func newChecker(t *testing.T, src *fakeSource, store *memStore, now time.Time) *service.Checker {
	t.Helper()
	n := 0
	return service.NewChecker(liveSource{src, now.Add(time.Hour)}, store, parser(t), func() time.Time { return now },
		func() string { n++; return fmt.Sprintf("a%d", n) })
}

// The frames of the fake have only price; the sma key reads as unknown, so the test rules use price.
const priceAbove10 = `{"left":{"price":{}},"op":"gt","right":{"value":10}}`

func TestCheckNewRuleThenNewCandles(t *testing.T) {
	src := &fakeSource{closes: map[string][]float64{"AAPL": {5, 9, 11}}} // days 0..2
	store := &memStore{progress: map[string]domain.Progress{}}
	now := day0.AddDate(0, 0, 3).Add(14 * time.Hour)
	c := newChecker(t, src, store, now)
	r := liveRule(t, c, "r1", priceAbove10)

	next, err := c.Check(context.Background(), "AAPL", []service.LiveRule{r})
	if err != nil {
		t.Fatal(err)
	}
	if !next.Equal(now.Add(time.Hour)) {
		t.Errorf("next = %s, want the source's expiry", next)
	}
	if got := src.calls[0]; got.days != 2 || got.prio != mddomain.Daily || !reflect.DeepEqual(got.keys, []condition.OperandKey{"price"}) {
		t.Errorf("frames call %+v, want 2 days of price at the daily priority", got)
	}
	if len(store.commits) != 1 {
		t.Fatalf("%d commits, want 1", len(store.commits))
	}
	cm := store.commits[0]
	if len(cm.Alerts) != 1 || cm.Alerts[0].ID != "a1" || cm.Alerts[0].UserID != "u1" || cm.Alerts[0].RuleID != "r1" ||
		!cm.Alerts[0].TriggeredAt.Equal(day0.AddDate(0, 0, 2)) || !cm.Alerts[0].DetectedAt.Equal(now) ||
		!reflect.DeepEqual(cm.Alerts[0].Values, map[condition.OperandKey]float64{"price": 11}) {
		t.Errorf("alerts %+v", cm.Alerts)
	}
	if want := []rulesdomain.RuleState{{RuleID: "r1", Symbol: "AAPL", Active: true}}; !reflect.DeepEqual(cm.States, want) {
		t.Errorf("states %+v", cm.States)
	}

	// Two new candles: a re-arm, then a firing. The load covers every day since the cursor.
	src.closes["AAPL"] = []float64{5, 9, 11, 8, 12}
	now = now.AddDate(0, 0, 2)
	c = newChecker(t, src, store, now)
	if _, err := c.Check(context.Background(), "AAPL", []service.LiveRule{r}); err != nil {
		t.Fatal(err)
	}
	if got := src.calls[1].days; got != 5 {
		t.Errorf("frames of %d days, want 5 (3 whole calendar days since the cursor, plus 2)", got)
	}
	cm = store.commits[1]
	if len(cm.Alerts) != 1 || !cm.Alerts[0].TriggeredAt.Equal(day0.AddDate(0, 0, 4)) {
		t.Errorf("alerts %+v, want one on day 4", cm.Alerts)
	}
	if p := store.progress["r1/AAPL"]; p != (domain.Progress{Active: true, Cursor: day0.AddDate(0, 0, 4)}) {
		t.Errorf("progress %+v", p)
	}

	// Nothing new: no commit.
	if _, err := c.Check(context.Background(), "AAPL", []service.LiveRule{r}); err != nil {
		t.Fatal(err)
	}
	if len(store.commits) != 2 {
		t.Errorf("%d commits, want no new one", len(store.commits))
	}
}

// A failed load changes nothing: an active rule stays active (no re-arm), the cursor stays.
func TestCheckFailedLoadDoesNotRearm(t *testing.T) {
	src := &fakeSource{closes: map[string][]float64{"AAPL": {11, 12, 9}}, fail: map[string]error{"AAPL": errors.New("503")}}
	start := domain.Progress{Active: true, Cursor: day0}
	store := &memStore{progress: map[string]domain.Progress{"r1/AAPL": start}}
	c := newChecker(t, src, store, day0.AddDate(0, 0, 3))
	r := liveRule(t, c, "r1", priceAbove10)
	if _, err := c.Check(context.Background(), "AAPL", []service.LiveRule{r}); err == nil {
		t.Fatal("no error")
	}
	if len(store.commits) != 0 || store.progress["r1/AAPL"] != start {
		t.Fatalf("commits %v, progress %+v", store.commits, store.progress["r1/AAPL"])
	}
}

func TestCheckCommitErrorIsReturned(t *testing.T) {
	src := &fakeSource{closes: map[string][]float64{"AAPL": {11, 12}}}
	store := &memStore{progress: map[string]domain.Progress{}, fail: errors.New("disk")}
	c := newChecker(t, src, store, day0.AddDate(0, 0, 3))
	if _, err := c.Check(context.Background(), "AAPL", []service.LiveRule{liveRule(t, c, "r1", priceAbove10)}); err == nil || !strings.Contains(err.Error(), "disk") {
		t.Fatalf("err = %v", err)
	}
}

// Rules on one symbol share one load of the union of their keys; each rule keeps its own progress.
func TestCheckSharesOneLoadPerSymbol(t *testing.T) {
	src := &fakeSource{closes: map[string][]float64{"AAPL": {5, 9, 11, 12}}}
	store := &memStore{progress: map[string]domain.Progress{"old/AAPL": {Cursor: day0}}}
	c := newChecker(t, src, store, day0.AddDate(0, 0, 4).Add(time.Hour))
	rs := []service.LiveRule{liveRule(t, c, "new", priceAbove10), liveRule(t, c, "old", above10)}
	if _, err := c.Check(context.Background(), "AAPL", rs); err != nil {
		t.Fatal(err)
	}
	if len(src.calls) != 1 {
		t.Fatalf("%d loads, want 1", len(src.calls))
	}
	if got := src.calls[0]; got.days != 6 || !slices.Equal(got.keys, []condition.OperandKey{"price", "sma(1day,series_type=close,time_period=9)"}) {
		t.Errorf("load %+v", got)
	}
	// "new" fires on the latest candle. "old" walks from day 1: price 9 makes it false whatever the sma;
	// on day 2 its sma is unknown (the fake has no sma), so it stops there.
	if p := store.progress["new/AAPL"]; p != (domain.Progress{Active: true, Cursor: day0.AddDate(0, 0, 3)}) {
		t.Errorf("new: %+v", p)
	}
	if p := store.progress["old/AAPL"]; p != (domain.Progress{Cursor: day0.AddDate(0, 0, 1)}) {
		t.Errorf("old: %+v", p)
	}
}

func TestRulesBySymbol(t *testing.T) {
	store := &memStore{rules: []rulesdomain.Rule{
		{ID: "r1", UserID: "u1", Symbols: []string{"AAPL", "MSFT"}, Condition: json.RawMessage(above10)},
		{ID: "bad", UserID: "u1", Symbols: []string{"AAPL"}, Condition: json.RawMessage(`{"nope":1}`)},
		{ID: "r2", UserID: "u2", Symbols: []string{"AAPL"}, Condition: json.RawMessage(priceAbove10)},
	}}
	rs, err := service.NewChecker(nil, store, parser(t), time.Now, nil).Rules(context.Background())
	if err == nil || !strings.Contains(err.Error(), "bad") {
		t.Errorf("err = %v, want the bad rule named", err)
	}
	ids := func(sym string) []string {
		var out []string
		for _, r := range rs[sym] {
			out = append(out, r.UserID+"/"+r.ID)
		}
		return out
	}
	if got := ids("AAPL"); !slices.Equal(got, []string{"u1/r1", "u2/r2"}) {
		t.Errorf("AAPL: %v", got)
	}
	if got := ids("MSFT"); !slices.Equal(got, []string{"u1/r1"}) {
		t.Errorf("MSFT: %v", got)
	}
}

var _ service.LiveSource = (*marketdata.Daily)(nil)
