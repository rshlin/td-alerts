package domain_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/daily/domain"
	"td-alerts/app/indicator"
)

func parse(t *testing.T, raw string) *condition.Condition {
	t.Helper()
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	c, err := condition.NewParser(cat).Parse(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var day0 = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)

// closes builds one step per close, a day apart.
func closes(prices ...float64) []domain.Step {
	steps := make([]domain.Step, len(prices))
	for i, p := range prices {
		steps[i] = domain.Step{Date: day0.AddDate(0, 0, i), Frame: condition.Frame{"price": condition.Of(p)}}
	}
	return steps
}

// dates returns the day numbers (from day0) of the alerts.
func dates(alerts []domain.Alert) []int {
	out := []int{}
	for _, a := range alerts {
		out = append(out, int(a.Date.Sub(day0)/(24*time.Hour)))
	}
	return out
}

func TestBacktestWalk(t *testing.T) {
	const above = `{"left":{"price":{}},"op":"gt","right":{"value":10}}`
	const crosses = `{"left":{"price":{}},"op":"crosses_above","right":{"value":10}}`
	tests := []struct {
		name  string
		cond  string
		steps []domain.Step
		days  int
		want  []int
	}{
		{"fires once while true, re-arms after false", above, closes(5, 5, 11, 12, 9, 13), 4, []int{2, 5}},
		{"the day before the window makes it active", above, closes(5, 11, 12, 9, 13), 3, []int{4}},
		{"the window starts on a false day", above, closes(11, 12, 9, 13), 2, []int{3}},
		{"crosses compare with the previous day", crosses, closes(5, 11, 12, 9, 13, 14), 5, []int{1, 4}},
		{"a crossing on the first window day uses the day before", crosses, closes(5, 9, 11), 1, []int{2}},
		{"a crossing before the window does not count", crosses, closes(5, 11, 12), 1, []int{}},
		{"a history shorter than the window", above, closes(11, 12), 30, []int{0}},
		{"no candles", above, nil, 30, []int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := domain.Backtest(parse(t, tt.cond), "AAPL", tt.steps, tt.days)
			if !reflect.DeepEqual(dates(got), tt.want) {
				t.Errorf("alert days = %v, want %v", dates(got), tt.want)
			}
		})
	}
}

func TestBacktestValuesAndUndecided(t *testing.T) {
	cond := parse(t, `{"all":[{"left":{"price":{}},"op":"gt","right":{"value":10}},{"left":{"field":"earnings.earnings.0.eps"},"op":"gt","right":{"value":1}}]}`)
	const eps condition.OperandKey = "earnings.earnings.0.eps"
	steps := []domain.Step{
		{Date: day0, Frame: condition.Frame{"price": condition.Of(11), eps: condition.Of(2)}},
		// Undecided (eps unknown) keeps the rule active: no second alert on the next true day.
		{Date: day0.AddDate(0, 0, 1), Frame: condition.Frame{"price": condition.Of(12)}},
		{Date: day0.AddDate(0, 0, 2), Frame: condition.Frame{"price": condition.Of(13), eps: condition.Of(2)}},
		// An absent operand is false and re-arms.
		{Date: day0.AddDate(0, 0, 3), Frame: condition.Frame{"price": condition.Of(14), eps: condition.None()}},
		{Date: day0.AddDate(0, 0, 4), Frame: condition.Frame{"price": condition.Of(15), eps: condition.Of(2)}},
	}
	got := domain.Backtest(cond, "AAPL", steps, 5)
	if !reflect.DeepEqual(dates(got), []int{0, 4}) {
		t.Fatalf("alert days = %v, want [0 4]", dates(got))
	}
	want := map[condition.OperandKey]float64{"price": 15, eps: 2}
	if got[1].Symbol != "AAPL" || !reflect.DeepEqual(got[1].Values, want) {
		t.Errorf("alert = %+v, want AAPL with %v", got[1], want)
	}
}
