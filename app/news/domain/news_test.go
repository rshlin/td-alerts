package domain

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/indicator"
)

var created = time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

func rule(t *testing.T, cond string) Rule {
	t.Helper()
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	p := condition.NewParser(cat)
	c, err := p.Parse(json.RawMessage(cond))
	if err != nil {
		t.Fatal(err)
	}
	r := Rule{ID: "r", UserID: "u", Cond: c, Created: created}
	for _, k := range c.Operands() {
		op, err := p.ParseKey(k)
		if err != nil {
			t.Fatal(err)
		}
		if op.Kind == condition.KindNews {
			r.Leaves = append(r.Leaves, Leaf{Key: k, MaxAge: time.Duration(op.MaxAgeHours * float64(time.Hour))})
		} else {
			r.Keys = append(r.Keys, k)
		}
	}
	return r
}

func item(id string, at time.Time) Item { return Item{ID: id, Title: "t " + id, Time: at} }

func fired(o Outcome) []string {
	out := []string{}
	for _, f := range o.Fired {
		out = append(out, f.Item.ID)
	}
	return out
}

func set(ids ...string) map[string]bool {
	m := map[string]bool{}
	for _, id := range ids {
		m[id] = true
	}
	return m
}

const news = `{"news":{}}`

func TestStep(t *testing.T) {
	old := item("old", created.Add(-2*time.Hour))    // before creation, inside the 24 h look back
	after := item("after", created.Add(time.Minute)) // published after creation
	late := item("late", created.Add(-time.Hour))    // dated before creation, not in the baseline
	tooOld := item("ancient", created.Add(-48*time.Hour))
	tests := []struct {
		name      string
		cond      string
		progress  Progress
		items     []Item
		cur       condition.Frame
		baseline  []string // nil: not taken on this step
		seen      []string
		wantFired []string
		undecided bool // an item is fresh but not decided
	}{
		{
			name: "first step takes the baseline; an old item does not fire, one after creation does",
			cond: news, items: []Item{after, old, tooOld},
			baseline: []string{"old", "after"}, seen: []string{"after"}, wantFired: []string{"after"},
		},
		{
			name: "an empty first list is still a baseline",
			cond: news, baseline: []string{},
		},
		{
			name: "a new id after the baseline fires, the baseline item does not",
			cond: news, progress: Progress{Taken: true, Baseline: set("old")}, items: []Item{old, item("n1", created.Add(time.Hour))},
			seen: []string{"n1"}, wantFired: []string{"n1"},
		},
		{
			name: "a late-published item (new id, dated before creation) fires",
			cond: news, progress: Progress{Taken: true, Baseline: set("old")}, items: []Item{old, late},
			seen: []string{"late"}, wantFired: []string{"late"},
		},
		{
			name:     "two new items in a row fire twice, oldest first",
			cond:     news,
			progress: Progress{Taken: true}, items: []Item{item("b", created.Add(2*time.Hour)), item("a", created.Add(time.Hour))},
			seen: []string{"a", "b"}, wantFired: []string{"a", "b"},
		},
		{
			name: "a seen id never fires again, also when the API lists it twice",
			cond: news, progress: Progress{Taken: true, Seen: set("after")}, items: []Item{after, after},
		},
		{
			name: "an id listed twice on one step fires once",
			cond: news, progress: Progress{Taken: true}, items: []Item{after, after},
			seen: []string{"after"}, wantFired: []string{"after"},
		},
		{
			name: "max_age_hours makes a recent baseline item fresh",
			cond: `{"news":{"max_age_hours":3}}`, items: []Item{old, tooOld},
			baseline: []string{"old"}, seen: []string{"old"}, wantFired: []string{"old"},
		},
		{
			name: "max_age_hours widens the look back",
			cond: `{"news":{"max_age_hours":72}}`, items: []Item{tooOld},
			baseline: []string{"ancient"}, seen: []string{"ancient"}, wantFired: []string{"ancient"},
		},
		{
			name:     "any [news, price > 500] with price above: decided, no extra alert",
			cond:     `{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`,
			progress: Progress{Taken: true}, items: []Item{after}, cur: condition.Frame{"price": condition.Of(600)},
			seen: []string{"after"},
		},
		{
			name:     "any [news, price > 500] with price below fires",
			cond:     `{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`,
			progress: Progress{Taken: true}, items: []Item{after}, cur: condition.Frame{"price": condition.Of(400)},
			seen: []string{"after"}, wantFired: []string{"after"},
		},
		{
			name:     "all [news, price > 500] with price unknown: not decided, not marked",
			cond:     `{"all":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`,
			progress: Progress{Taken: true}, items: []Item{after}, undecided: true,
		},
		{
			name:     "all [news, price > 500] with price below: decided, no alert",
			cond:     `{"all":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`,
			progress: Progress{Taken: true}, items: []Item{after}, cur: condition.Frame{"price": condition.Of(400)},
			seen: []string{"after"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := rule(t, tt.cond)
			o := Step(r, tt.progress, tt.items, nil, tt.cur)
			if o.TakeBaseline != (tt.baseline != nil) || (tt.baseline != nil && !reflect.DeepEqual(o.Baseline, tt.baseline)) {
				t.Errorf("baseline %v (taken %v), want %v", o.Baseline, o.TakeBaseline, tt.baseline)
			}
			if !reflect.DeepEqual(o.Seen, tt.seen) {
				t.Errorf("seen %v, want %v", o.Seen, tt.seen)
			}
			if got := fired(o); !reflect.DeepEqual(got, append([]string{}, tt.wantFired...)) {
				t.Errorf("fired %v, want %v", got, tt.wantFired)
			}
			if Pending(r, tt.progress, tt.items) != (len(tt.seen) > 0 || tt.undecided) {
				t.Errorf("Pending disagrees with the step")
			}
		})
	}
}

// The values of a news alert are the rule's other operands present on the candle; the news leaf is not
// a value.
func TestFiredValues(t *testing.T) {
	r := rule(t, `{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`)
	o := Step(r, Progress{Taken: true}, []Item{item("a", created.Add(time.Hour))}, nil, condition.Frame{"price": condition.Of(400)})
	if len(o.Fired) != 1 || !reflect.DeepEqual(o.Fired[0].Values, map[condition.OperandKey]float64{"price": 400}) {
		t.Errorf("fired %+v, want one alert with price 400", o.Fired)
	}
}

// With two leaves of different ages, an item is true only for the leaves it is fresh for.
func TestLeavesAreFreshSeparately(t *testing.T) {
	r := rule(t, `{"all":[{"news":{}},{"news":{"max_age_hours":5}}]}`)
	recent := item("recent", created.Add(-time.Hour)) // in the baseline: fresh only for max_age_hours=5
	if o := Step(r, Progress{}, []Item{recent}, nil, nil); len(o.Fired) != 0 || !reflect.DeepEqual(o.Seen, []string{"recent"}) {
		t.Errorf("seen %v fired %v, want it decided without an alert", o.Seen, fired(o))
	}
}

func TestEnglish(t *testing.T) {
	for langs, want := range map[string]bool{"en-US": true, "EN": true, "en": true, "es": false, "": false, "e": false} {
		if got := English([]string{langs}); got != want {
			t.Errorf("English(%q) = %v, want %v", langs, got, want)
		}
	}
	if !English([]string{"fr", "en-GB"}) || English(nil) {
		t.Error("English over a list")
	}
}

func TestStart(t *testing.T) {
	if got := rule(t, news).Start(); !got.Equal(created.Add(-24 * time.Hour)) {
		t.Errorf("start %v, want 24 h before creation", got)
	}
	if got := rule(t, `{"news":{"max_age_hours":30}}`).Start(); !got.Equal(created.Add(-30 * time.Hour)) {
		t.Errorf("start %v, want 30 h before creation", got)
	}
}
