package controller_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"td-alerts/app/api"
	"td-alerts/app/condition"
	"td-alerts/app/indicator"
	"td-alerts/app/platform/apperr"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/controller"
	"td-alerts/app/stream/domain"
	"td-alerts/app/stream/service"
)

type fakeIngest struct {
	got []domain.Tick
	err error
}

func (f *fakeIngest) Ingest(_ context.Context, ticks []domain.Tick) (int, error) {
	f.got = ticks
	if f.err != nil {
		return 0, f.err
	}
	return len(ticks), nil
}

var recv = time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)

func request(t *testing.T, ticks ...string) api.EvalTicksRequestObject {
	t.Helper()
	body := api.EvalTicksRequest{}
	for _, s := range ticks {
		body.Ticks = append(body.Ticks, json.RawMessage(s))
	}
	return api.EvalTicksRequestObject{Body: &body}
}

func TestAccepts(t *testing.T) {
	f := &fakeIngest{}
	c := controller.New(f, func() time.Time { return recv })
	res, err := c.EvalTicks(context.Background(), request(t,
		`{"symbol":"EVAL:A","price":1.0849,"timestamp":"2026-12-12T15:00:00.120Z"}`,
		`{"symbol":"EVAL:A","price":1.0852,"timestamp":"2026-12-12T15:00:00.480+00:00"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := res.(api.EvalTicks200JSONResponse); !ok || got.Accepted != 2 {
		t.Fatalf("response = %#v, want accepted 2", res)
	}
	want := time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC)
	if len(f.got) != 2 || f.got[1].Price != 1.0852 || !f.got[1].TS.Equal(want) || !f.got[1].ReceivedAt.Equal(recv) {
		t.Fatalf("ticks = %#v", f.got)
	}
}

func TestRejectsBadRequests(t *testing.T) {
	good := `{"symbol":"EVAL:A","price":1,"timestamp":"2026-12-12T15:00:00Z"}`
	cases := []struct {
		name  string
		ticks []string
		want  string
	}{
		{"empty", nil, "ticks is required"},
		{"price missing at 4th", []string{good, good, good, `{"symbol":"EVAL:A","timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[3]: price is required"},
		{"symbol missing", []string{`{"price":1,"timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[0]: symbol is required"},
		{"not EVAL", []string{good, `{"symbol":"EUR/USD","price":1,"timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[1]: symbol"},
		{"bare prefix", []string{`{"symbol":"EVAL:","price":1,"timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[0]: symbol"},
		{"timestamp missing", []string{`{"symbol":"EVAL:A","price":1}`}, "ticks[0]: timestamp is required"},
		{"timestamp bad", []string{`{"symbol":"EVAL:A","price":1,"timestamp":"yesterday"}`}, "ticks[0]: timestamp"},
		{"price string", []string{good, `{"symbol":"EVAL:A","price":"1","timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[1]: price must be a number"},
		{"symbol number", []string{`{"symbol":5,"price":1,"timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[0]: symbol must be a string"},
		{"price zero", []string{`{"symbol":"EVAL:A","price":0,"timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[0]: price must be a positive finite number"},
		{"price negative", []string{`{"symbol":"EVAL:A","price":-1,"timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[0]: price must be a positive finite number"},
		{"price overflow", []string{`{"symbol":"EVAL:A","price":1e999,"timestamp":"2026-12-12T15:00:00Z"}`}, "ticks[0]: price must be a positive finite number"},
		{"unknown field", []string{`{"symbol":"EVAL:A","price":1,"timestamp":"2026-12-12T15:00:00Z","x":1}`}, "ticks[0]:"},
		{"not an object", []string{`7`}, "ticks[0]:"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeIngest{}
			c := controller.New(f, nil)
			_, err := c.EvalTicks(context.Background(), request(t, tc.ticks...))
			if !errors.Is(err, apperr.Invalid) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want Invalid containing %q", err, tc.want)
			}
			if f.got != nil {
				t.Fatalf("ingest called with %v", f.got)
			}
		})
	}
}

func TestPassesIngestErrorThrough(t *testing.T) {
	want := apperr.New(apperr.Invalid, "ticks[1]: EVAL:A timestamp is before the previous tick")
	c := controller.New(&fakeIngest{err: want}, nil)
	_, err := c.EvalTicks(context.Background(), request(t, `{"symbol":"EVAL:A","price":1,"timestamp":"2026-12-12T15:00:00Z"}`))
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}

// engineIngest is the real in-memory engine behind the port; 5a's service adds the commit.
type engineIngest struct {
	e      *service.Engine
	alerts *[]string
}

func (g engineIngest) Ingest(ctx context.Context, ticks []domain.Tick) (int, error) {
	step, err := g.e.Apply(ctx, ticks)
	if err != nil {
		return 0, err
	}
	for _, a := range step.Alerts {
		*g.alerts = append(*g.alerts, a.RuleID+"@"+a.TriggeredAt.Format(time.RFC3339Nano))
	}
	return len(ticks), nil
}

func TestRealEngineFiresAndRejectsOutOfOrder(t *testing.T) {
	cat, err := indicator.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	eng := service.New(service.DefaultConfig(), condition.NewParser(cat), service.Deps{})
	rule := rules.Rule{ID: "r1", UserID: "u1", Name: "r1", Symbols: []string{"EVAL:A"}, Class: rules.ClassStream,
		Condition: json.RawMessage(`{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"sma","interval":"1min","time_period":2}}}`)}
	if err := eng.Change(context.Background(), rules.Change{Kind: rules.ChangeCreate, Rule: rule}, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	var fired []string
	c := controller.New(engineIngest{eng, &fired}, nil)
	tick := func(price string, ts string) string {
		return `{"symbol":"EVAL:A","price":` + price + `,"timestamp":"` + ts + `"}`
	}
	res, err := c.EvalTicks(context.Background(), request(t,
		tick("1", "2026-12-12T15:00:10Z"), tick("1", "2026-12-12T15:01:10Z"),
		tick("1", "2026-12-12T15:02:10Z"), tick("5", "2026-12-12T15:02:20.480Z")))
	if err != nil {
		t.Fatal(err)
	}
	if got := res.(api.EvalTicks200JSONResponse); got.Accepted != 4 {
		t.Fatalf("accepted = %d", got.Accepted)
	}
	if len(fired) != 1 || fired[0] != "r1@2026-12-12T15:02:20.48Z" {
		t.Fatalf("fired = %v, want r1 on the 5 tick", fired)
	}
	_, err = c.EvalTicks(context.Background(), request(t,
		tick("3", "2026-12-12T15:03:00Z"), tick("3", "2026-12-12T15:02:00Z")))
	if !errors.Is(err, apperr.Invalid) || !strings.Contains(err.Error(), "ticks[1]") {
		t.Fatalf("out-of-order err = %v, want Invalid naming ticks[1]", err)
	}
}
