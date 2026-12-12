package condition_test

import (
	"encoding/json"
	"testing"

	"td-alerts/app/condition"
)

func mustParse(t *testing.T, p *condition.Parser, s string) *condition.Condition {
	t.Helper()
	c, err := p.Parse(json.RawMessage(s))
	if err != nil {
		t.Fatalf("Parse(%s): %v", s, err)
	}
	return c
}

var (
	unknown = condition.Value{}
	absent  = condition.None()
	of      = condition.Of
)

func TestEvalComparison(t *testing.T) {
	p := newParser(t)
	cmp := func(op string) *condition.Condition {
		return mustParse(t, p, `{"left":{"price":{}},"op":"`+op+`","right":{"field":"statistics.x.y"}}`)
	}
	const field = condition.OperandKey("statistics.x.y")
	frame := func(l, r condition.Value) condition.Frame { return condition.Frame{"price": l, field: r} }
	cases := []struct {
		op        string
		prev, cur condition.Frame
		want      condition.Truth
	}{
		{"gt", nil, frame(of(2), of(1)), condition.True},
		{"gt", nil, frame(of(1), of(1)), condition.False},
		{"gte", nil, frame(of(1), of(1)), condition.True},
		{"lt", nil, frame(of(0), of(1)), condition.True},
		{"lt", nil, frame(of(1), of(1)), condition.False},
		{"lte", nil, frame(of(1), of(1)), condition.True},
		{"lte", nil, frame(of(2), of(1)), condition.False},
		// Absent dominates: false even next to an unknown operand.
		{"gt", nil, frame(absent, of(1)), condition.False},
		{"gt", nil, frame(of(2), absent), condition.False},
		{"gt", nil, frame(unknown, absent), condition.False},
		{"gt", nil, frame(unknown, of(1)), condition.Undecided},
		{"gt", nil, frame(of(2), unknown), condition.Undecided},
		{"gt", nil, condition.Frame{}, condition.Undecided},
		// Crossings: prev left <= right, cur left > right.
		{"crosses_above", frame(of(1), of(1)), frame(of(2), of(1)), condition.True},
		{"crosses_above", frame(of(0), of(1)), frame(of(2), of(1)), condition.True},
		{"crosses_above", frame(of(1.5), of(1)), frame(of(2), of(1)), condition.False},
		{"crosses_above", frame(of(0), of(1)), frame(of(1), of(1)), condition.False},
		{"crosses_above", nil, frame(of(2), of(1)), condition.False},
		{"crosses_above", frame(unknown, of(1)), frame(of(2), of(1)), condition.False},
		{"crosses_above", frame(absent, of(1)), frame(of(2), of(1)), condition.False},
		{"crosses_above", frame(of(0), of(1)), frame(unknown, of(1)), condition.Undecided},
		{"crosses_above", frame(of(0), of(1)), frame(absent, of(1)), condition.False},
		{"crosses_below", frame(of(1), of(1)), frame(of(0), of(1)), condition.True},
		{"crosses_below", frame(of(0.5), of(1)), frame(of(0), of(1)), condition.False},
		{"crosses_below", frame(of(2), of(1)), frame(of(1), of(1)), condition.False},
		{"crosses_below", frame(of(2), unknown), frame(of(0), of(1)), condition.False},
	}
	for _, c := range cases {
		if got := cmp(c.op).Eval(c.prev, c.cur); got != c.want {
			t.Errorf("%s prev=%v cur=%v: got %s, want %s", c.op, c.prev, c.cur, got, c.want)
		}
	}
}

func TestEvalConstantsNeedNoFrame(t *testing.T) {
	c := mustParse(t, newParser(t), `{"left":{"value":2},"op":"crosses_above","right":{"value":1}}`)
	// Constants never change, so they never cross.
	if got := c.Eval(nil, nil); got != condition.False {
		t.Errorf("got %s", got)
	}
	c = mustParse(t, newParser(t), `{"left":{"value":2},"op":"gt","right":{"value":1}}`)
	if got := c.Eval(nil, nil); got != condition.True {
		t.Errorf("got %s", got)
	}
}

func TestEvalAllAny(t *testing.T) {
	p := newParser(t)
	// Each leaf reads its own field, so the test sets each child's truth directly.
	leaf := func(i string) string {
		return `{"left":{"field":"f.` + i + `"},"op":"gt","right":{"value":0}}`
	}
	all := mustParse(t, p, `{"all":[`+leaf("a")+`,`+leaf("b")+`]}`)
	anyC := mustParse(t, p, `{"any":[`+leaf("a")+`,`+leaf("b")+`]}`)
	val := map[condition.Truth]condition.Value{condition.True: of(1), condition.False: of(0), condition.Undecided: unknown}
	T, F, U := condition.True, condition.False, condition.Undecided
	cases := []struct{ a, b, all, any condition.Truth }{
		{T, T, T, T},
		{T, F, F, T},
		{F, F, F, F},
		{T, U, U, T},
		{F, U, F, U},
		{U, U, U, U},
		{U, F, F, U},
		{U, T, U, T},
	}
	for _, c := range cases {
		cur := condition.Frame{"f.a": val[c.a], "f.b": val[c.b]}
		if got := all.Eval(nil, cur); got != c.all {
			t.Errorf("all(%s, %s) = %s, want %s", c.a, c.b, got, c.all)
		}
		if got := anyC.Eval(nil, cur); got != c.any {
			t.Errorf("any(%s, %s) = %s, want %s", c.a, c.b, got, c.any)
		}
	}
}

func TestEvalNews(t *testing.T) {
	p := newParser(t)
	c := mustParse(t, p, `{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`)
	cases := []struct {
		cur  condition.Frame
		want condition.Truth
	}{
		{condition.Frame{"news": of(1), "price": of(100)}, condition.True},
		// A candle step carries no news: the leaf is false, the price decides.
		{condition.Frame{"price": of(100)}, condition.False},
		{condition.Frame{"price": of(600)}, condition.True},
		{condition.Frame{"news": of(0), "price": of(100)}, condition.False},
		{condition.Frame{"news": unknown}, condition.Undecided},
	}
	for _, tc := range cases {
		if got := c.Eval(nil, tc.cur); got != tc.want {
			t.Errorf("Eval(%v) = %s, want %s", tc.cur, got, tc.want)
		}
	}
}

func TestTruthString(t *testing.T) {
	for tr, want := range map[condition.Truth]string{
		condition.Undecided: "undecided", condition.False: "false", condition.True: "true", 7: "Truth(7)",
	} {
		if tr.String() != want {
			t.Errorf("%d: %s", tr, tr)
		}
	}
}
