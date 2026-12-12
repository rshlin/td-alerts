package domain_test

import (
	"reflect"
	"testing"
	"time"

	"td-alerts/app/condition"
	"td-alerts/app/daily/domain"
)

func day(i int) time.Time { return day0.AddDate(0, 0, i) }

func TestLiveWalk(t *testing.T) {
	const above = `{"left":{"price":{}},"op":"gt","right":{"value":10}}`
	const crosses = `{"left":{"price":{}},"op":"crosses_above","right":{"value":10}}`
	tests := []struct {
		name  string
		cond  string
		start domain.Progress
		steps []domain.Step
		want  []int
		end   domain.Progress
	}{
		{"a new rule is checked on the latest candle only, inactive at first", above,
			domain.Progress{}, closes(11, 12, 13), []int{2}, domain.Progress{Active: true, Cursor: day(2)}},
		{"a new rule false on the latest candle", above,
			domain.Progress{}, closes(11, 12, 9), nil, domain.Progress{Cursor: day(2)}},
		{"a new rule's crossing uses the candle before the latest", crosses,
			domain.Progress{}, closes(11, 9, 11), []int{2}, domain.Progress{Active: true, Cursor: day(2)}},
		{"no crossing on a new rule when the candle before was already above", crosses,
			domain.Progress{}, closes(5, 11, 12), nil, domain.Progress{Cursor: day(2)}},
		{"only candles after the cursor, fire and re-arm", above,
			domain.Progress{Cursor: day(1)}, closes(11, 12, 13, 9, 14), []int{2, 4}, domain.Progress{Active: true, Cursor: day(4)}},
		{"an active rule does not fire again", above,
			domain.Progress{Active: true, Cursor: day(1)}, closes(11, 12, 13), nil, domain.Progress{Active: true, Cursor: day(2)}},
		{"crosses after the cursor compare with the cursor candle", crosses,
			domain.Progress{Cursor: day(1)}, closes(5, 9, 11), []int{2}, domain.Progress{Active: true, Cursor: day(2)}},
		{"nothing after the cursor", above,
			domain.Progress{Active: true, Cursor: day(2)}, closes(11, 12, 13), nil, domain.Progress{Active: true, Cursor: day(2)}},
		{"no candles at all", above, domain.Progress{}, nil, nil, domain.Progress{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			end, alerts := domain.Live(parse(t, tt.cond), "AAPL", tt.start, tt.steps)
			if got := dates(alerts); !reflect.DeepEqual(got, append([]int{}, tt.want...)) {
				t.Errorf("alerts on days %v, want %v", got, tt.want)
			}
			if end != tt.end {
				t.Errorf("progress %+v, want %+v", end, tt.end)
			}
		})
	}
}

// An unknown operand stops the walk on that candle: no firing, no re-arming, and the cursor stays
// before it so the candle is checked again.
func TestLiveStopsOnAnUndecidedCandle(t *testing.T) {
	const cond = `{"left":{"price":{}},"op":"gt","right":{"field":"statistics.x.y"}}`
	frame := func(price float64, field condition.Value) condition.Frame {
		return condition.Frame{"price": condition.Of(price), "statistics.x.y": field}
	}
	steps := []domain.Step{
		{Date: day(0), Frame: frame(5, condition.Of(10))},
		{Date: day(1), Frame: frame(5, condition.Value{})}, // unknown
		{Date: day(2), Frame: frame(11, condition.Of(10))},
	}
	start := domain.Progress{Active: true, Cursor: day(0)}
	end, alerts := domain.Live(parse(t, cond), "AAPL", start, steps)
	if len(alerts) != 0 || end != start {
		t.Fatalf("alerts %v, progress %+v; want none and %+v", alerts, end, start)
	}

	// Once the value is known, the walk goes on from the same candle.
	steps[1].Frame = frame(5, condition.Of(10))
	end, alerts = domain.Live(parse(t, cond), "AAPL", start, steps)
	if got := dates(alerts); !reflect.DeepEqual(got, []int{2}) || end != (domain.Progress{Active: true, Cursor: day(2)}) {
		t.Fatalf("alerts on days %v, progress %+v", got, end)
	}
}

// The values of an alert are the rule's own operands, even when the frame carries more keys (other
// rules on the same symbol share one load).
func TestLiveValuesAreTheRulesOperands(t *testing.T) {
	steps := []domain.Step{{Date: day(0), Frame: condition.Frame{"price": condition.Of(11), "other": condition.Of(1)}}}
	_, alerts := domain.Live(parse(t, `{"left":{"price":{}},"op":"gt","right":{"value":10}}`), "AAPL", domain.Progress{}, steps)
	if len(alerts) != 1 || !reflect.DeepEqual(alerts[0].Values, map[condition.OperandKey]float64{"price": 11}) {
		t.Fatalf("alerts %+v", alerts)
	}
}
