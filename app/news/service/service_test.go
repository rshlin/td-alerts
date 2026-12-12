package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	mddomain "td-alerts/app/marketdata/domain"
	marketdata "td-alerts/app/marketdata/service"
	"td-alerts/app/news/domain"
	"td-alerts/app/news/service"
	rulesdomain "td-alerts/app/rules/domain"
)

var (
	created = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	now     = time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
)

type fakeReleases struct {
	list    []marketdata.PressRelease
	err     error
	queries []marketdata.PressReleaseQuery
}

func (f *fakeReleases) PressReleases(_ context.Context, q marketdata.PressReleaseQuery) ([]marketdata.PressRelease, error) {
	f.queries = append(f.queries, q)
	return f.list, f.err
}

type framesCall struct {
	keys []condition.OperandKey
	days int
	prio mddomain.Priority
}

type fakeCandles struct {
	frames []marketdata.DailyFrame
	err    error
	calls  []framesCall
}

func (f *fakeCandles) Frames(_ context.Context, _ string, keys []condition.OperandKey, days int, prio mddomain.Priority) ([]marketdata.DailyFrame, error) {
	f.calls = append(f.calls, framesCall{keys, days, prio})
	return f.frames, f.err
}

type fakeStore struct {
	rules    []rulesdomain.Rule
	progress map[string]domain.Progress
	commits  []domain.Commit
}

func (f *fakeStore) DailyRules(context.Context) ([]rulesdomain.Rule, error) { return f.rules, nil }

func (f *fakeStore) Progress(_ context.Context, _ string, ids []string) (map[string]domain.Progress, error) {
	out := map[string]domain.Progress{}
	for _, id := range ids {
		if p, ok := f.progress[id]; ok {
			out[id] = p
		}
	}
	return out, nil
}

func (f *fakeStore) Commit(_ context.Context, c domain.Commit) error {
	f.commits = append(f.commits, c)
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

func newChecker(t *testing.T, r *fakeReleases, c *fakeCandles, s *fakeStore) *service.Checker {
	n := 0
	return service.NewChecker(r, c, s, parser(t), service.Paging{PageSize: 50, MaxPages: 20},
		func() time.Time { return now },
		func() string { n++; return "a" + string(rune('0'+n)) })
}

func stored(id, cond string, at time.Time, symbols ...string) rulesdomain.Rule {
	return rulesdomain.Rule{ID: id, UserID: "u-" + id, Symbols: symbols, Condition: json.RawMessage(cond), Class: rulesdomain.ClassDaily, CreatedAt: at}
}

func rulesOf(t *testing.T, s *fakeStore, symbol string) []domain.Rule {
	t.Helper()
	all, err := newChecker(t, &fakeReleases{}, &fakeCandles{}, s).Rules(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return all[symbol]
}

func release(id string, at time.Time, lang string) marketdata.PressRelease {
	return marketdata.PressRelease{ID: id, Title: "T " + id, URL: "https://x/" + id, Time: at, Languages: []string{lang}}
}

const priceAbove500 = `{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`

func TestRulesKeepsOnlyNewsRules(t *testing.T) {
	s := &fakeStore{rules: []rulesdomain.Rule{
		stored("n", `{"news":{"max_age_hours":6}}`, created, "AAPL", "MSFT"),
		stored("d", `{"left":{"price":{}},"op":"gt","right":{"value":1}}`, created, "AAPL"),
		stored("bad", `{"nope":1}`, created, "AAPL"),
		stored("mix", priceAbove500, created, "AAPL"),
	}}
	got, err := newChecker(t, &fakeReleases{}, &fakeCandles{}, s).Rules(context.Background())
	if err == nil {
		t.Error("a stored rule that does not parse was not reported")
	}
	if len(got) != 2 || len(got["AAPL"]) != 2 || len(got["MSFT"]) != 1 {
		t.Fatalf("rules by symbol = %v", got)
	}
	n, mix := got["AAPL"][0], got["AAPL"][1]
	if n.ID != "n" || len(n.Leaves) != 1 || n.Leaves[0].MaxAge != 6*time.Hour || len(n.Keys) != 0 || !n.Created.Equal(created) {
		t.Errorf("news rule %+v", n)
	}
	if mix.ID != "mix" || !reflect.DeepEqual(mix.Keys, []condition.OperandKey{"price"}) {
		t.Errorf("mixed rule %+v", mix)
	}
}

// One list for every rule of the symbol, from the earliest start; only English items count; a pure
// news rule needs no candle; the alert carries the item's time, id, title and url.
func TestCheckSharesOneListAndFires(t *testing.T) {
	s := &fakeStore{
		rules: []rulesdomain.Rule{
			stored("old", `{"news":{}}`, created.Add(-time.Hour), "AAPL"),
			stored("new", `{"news":{}}`, created, "AAPL"),
		},
		progress: map[string]domain.Progress{"old": {Taken: true}, "new": {Taken: true}},
	}
	rules := rulesOf(t, s, "AAPL")
	at := created.Add(time.Hour)
	r := &fakeReleases{list: []marketdata.PressRelease{release("en1", at, "en-US"), release("es1", at, "es")}}
	c := &fakeCandles{}
	if err := newChecker(t, r, c, s).Check(context.Background(), "AAPL", rules); err != nil {
		t.Fatal(err)
	}
	if len(r.queries) != 1 || !r.queries[0].Start.Equal(created.Add(-25*time.Hour)) || r.queries[0].PageSize != 50 || r.queries[0].MaxPages != 20 {
		t.Errorf("queries %+v, want one from 25 h before the newer rule's creation", r.queries)
	}
	if len(c.calls) != 0 {
		t.Errorf("candles loaded for pure news rules: %+v", c.calls)
	}
	if len(s.commits) != 1 || len(s.commits[0].Alerts) != 2 || len(s.commits[0].Seen) != 2 {
		t.Fatalf("commits %+v, want one with two alerts and two marks", s.commits)
	}
	a := s.commits[0].Alerts[0]
	want := map[string]string{"news_id": "en1", "title": "T en1", "url": "https://x/en1"}
	if !a.TriggeredAt.Equal(at) || !a.DetectedAt.Equal(now) || !reflect.DeepEqual(a.Text, want) || a.Symbol != "AAPL" || a.UserID != "u-"+a.RuleID {
		t.Errorf("alert %+v", a)
	}
}

func TestCheckFailedListChangesNothing(t *testing.T) {
	s := &fakeStore{rules: []rulesdomain.Rule{stored("r", `{"news":{}}`, created, "AAPL")}}
	boom := errors.New("boom")
	err := newChecker(t, &fakeReleases{err: boom}, &fakeCandles{}, s).Check(context.Background(), "AAPL", rulesOf(t, s, "AAPL"))
	if !errors.Is(err, boom) || len(s.commits) != 0 {
		t.Errorf("err %v, commits %v; want the error and no commit", err, s.commits)
	}
}

// The other operands come from the latest closed candle at the news priority; when that load fails,
// the rule that needs it stays undecided while a pure news rule goes on, and the error is returned.
func TestCheckLoadsCandlesOnlyWhenNeeded(t *testing.T) {
	s := &fakeStore{
		rules: []rulesdomain.Rule{
			stored("mix", priceAbove500, created, "AAPL"),
			stored("pure", `{"news":{}}`, created, "AAPL"),
		},
		progress: map[string]domain.Progress{"mix": {Taken: true}, "pure": {Taken: true}},
	}
	rules := rulesOf(t, s, "AAPL")
	r := &fakeReleases{list: []marketdata.PressRelease{release("n1", created.Add(time.Hour), "en")}}

	failing := &fakeCandles{err: errors.New("down")}
	if err := newChecker(t, r, failing, s).Check(context.Background(), "AAPL", rules); err == nil {
		t.Error("a failed candle load was not reported")
	}
	if want := []framesCall{{[]condition.OperandKey{"price"}, 2, mddomain.News}}; !reflect.DeepEqual(failing.calls, want) {
		t.Errorf("frames calls %+v, want %+v", failing.calls, want)
	}
	if len(s.commits) != 1 || !reflect.DeepEqual(s.commits[0].Seen, []domain.Mark{{RuleID: "pure", Symbol: "AAPL", ID: "n1"}}) {
		t.Fatalf("commits %+v, want only the pure rule's mark", s.commits)
	}

	// Price 600: any [news, price > 500] holds without the news, so no extra alert.
	s.commits = nil
	s.progress["pure"] = domain.Progress{Taken: true, Seen: map[string]bool{"n1": true}}
	day := func(d int, price float64) marketdata.DailyFrame {
		return marketdata.DailyFrame{Date: time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC), Frame: condition.Frame{"price": condition.Of(price)}}
	}
	ok := &fakeCandles{frames: []marketdata.DailyFrame{day(1, 400), day(2, 600)}}
	if err := newChecker(t, r, ok, s).Check(context.Background(), "AAPL", rules); err != nil {
		t.Fatal(err)
	}
	if len(s.commits) != 1 || len(s.commits[0].Alerts) != 0 || len(s.commits[0].Seen) != 1 {
		t.Errorf("commits %+v, want the id decided without an alert", s.commits)
	}

	// Nothing fresh: no candle is loaded and nothing is written.
	s.commits = nil
	s.progress["mix"] = domain.Progress{Taken: true, Seen: map[string]bool{"n1": true}}
	idle := &fakeCandles{}
	if err := newChecker(t, r, idle, s).Check(context.Background(), "AAPL", rules); err != nil || len(idle.calls) != 0 || len(s.commits) != 0 {
		t.Errorf("err %v, frames calls %d, commits %d; want none", err, len(idle.calls), len(s.commits))
	}
}

// A symbol without closed candles has no price: the comparison is false, not unknown, so the news
// alone decides.
func TestCheckWithoutCandlesIsAbsent(t *testing.T) {
	s := &fakeStore{rules: []rulesdomain.Rule{stored("mix", priceAbove500, created, "AAPL")}, progress: map[string]domain.Progress{"mix": {Taken: true}}}
	r := &fakeReleases{list: []marketdata.PressRelease{release("n1", created.Add(time.Hour), "en")}}
	if err := newChecker(t, r, &fakeCandles{}, s).Check(context.Background(), "AAPL", rulesOf(t, s, "AAPL")); err != nil {
		t.Fatal(err)
	}
	if len(s.commits) != 1 || len(s.commits[0].Alerts) != 1 || len(s.commits[0].Alerts[0].Values) != 0 {
		t.Errorf("commits %+v, want one alert without values", s.commits)
	}
}

// The first step writes the baseline (with the old item) even when nothing fires.
func TestCheckTakesTheBaseline(t *testing.T) {
	s := &fakeStore{rules: []rulesdomain.Rule{stored("r", `{"news":{}}`, created, "AAPL")}}
	r := &fakeReleases{list: []marketdata.PressRelease{release("old", created.Add(-time.Hour), "en"), release("fr", created.Add(-time.Hour), "fr")}}
	if err := newChecker(t, r, &fakeCandles{}, s).Check(context.Background(), "AAPL", rulesOf(t, s, "AAPL")); err != nil {
		t.Fatal(err)
	}
	want := []domain.Baseline{{RuleID: "r", Symbol: "AAPL", IDs: []string{"old"}}}
	if len(s.commits) != 1 || !reflect.DeepEqual(s.commits[0].Baselines, want) || len(s.commits[0].Alerts) != 0 {
		t.Errorf("commits %+v, want baseline %v and no alert", s.commits, want)
	}
	if slices.ContainsFunc(s.commits[0].Seen, func(m domain.Mark) bool { return m.ID == "fr" }) {
		t.Error("a French item was decided")
	}
}

// The text keys of a news alert share the values object with operand keys, so no key the parser can
// produce may equal one: every key it produces is canonical and round-trips through ParseKey, and
// ParseKey rejects each text key; neither a field nor an indicator by that name parses either.
func TestTextKeysAreNeverOperandKeys(t *testing.T) {
	p := parser(t)
	for _, k := range []string{service.TextID, service.TextTitle, service.TextURL} {
		if op, err := p.ParseKey(condition.OperandKey(k)); err == nil {
			t.Errorf("%q parses as an operand key: %+v", k, op)
		}
		for _, operand := range []string{`{"field":"` + k + `"}`, `{"indicator":{"name":"` + k + `","interval":"1day"}}`} {
			cond := `{"left":` + operand + `,"op":"gt","right":{"value":1}}`
			if c, err := p.Parse(json.RawMessage(cond)); err == nil {
				if slices.Contains(c.Operands(), condition.OperandKey(k)) {
					t.Errorf("%s yields the operand key %q", cond, k)
				}
			}
		}
	}
}
