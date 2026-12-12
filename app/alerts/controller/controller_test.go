package controller

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"td-alerts/app/alerts/domain"
	"td-alerts/app/api"
	"td-alerts/app/condition"
)

type fakeService struct {
	user, since string
	out         []domain.Alert
	err         error
}

func (f *fakeService) List(_ context.Context, user, since string) ([]domain.Alert, error) {
	f.user, f.since = user, since
	return f.out, f.err
}

func TestListAlertsFormat(t *testing.T) {
	svc := &fakeService{out: []domain.Alert{{
		ID: "a1", UserID: "u1", RuleID: "r1", Symbol: "EVAL:A",
		TriggeredAt: time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC),
		DetectedAt:  time.Date(2026, 12, 12, 18, 4, 10, 12_000, time.FixedZone("x", 3*3600)),
		Values:      map[condition.OperandKey]float64{"price": 1.0852},
	}}}
	since := "2026-12-12"
	resp, err := New(svc).ListAlerts(context.Background(), api.ListAlertsRequestObject{UserId: "u1", Params: api.ListAlertsParams{Since: &since}})
	if err != nil {
		t.Fatal(err)
	}
	if svc.user != "u1" || svc.since != since {
		t.Errorf("service got user %q since %q", svc.user, svc.since)
	}
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"alerts":[{"alert_id":"a1","detected_at":"2026-12-12T15:04:10.000012Z","rule_id":"r1","symbol":"EVAL:A","triggered_at":"2026-12-12T15:00:00.480Z","values":{"price":1.0852}}]}`
	if string(b) != want {
		t.Errorf("body = %s\nwant   %s", b, want)
	}
}

func TestListAlertsEmptyIsArray(t *testing.T) {
	resp, err := New(&fakeService{}).ListAlerts(context.Background(), api.ListAlertsRequestObject{UserId: "u1"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(resp)
	if string(b) != `{"alerts":[]}` {
		t.Errorf("body = %s, want an empty array", b)
	}
}

func TestListAlertsPassesErrors(t *testing.T) {
	boom := errors.New("boom")
	if _, err := New(&fakeService{err: boom}).ListAlerts(context.Background(), api.ListAlertsRequestObject{}); !errors.Is(err, boom) {
		t.Errorf("err = %v, want boom", err)
	}
}
