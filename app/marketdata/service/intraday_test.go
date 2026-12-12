package service_test

import (
	"context"
	"testing"
	"time"

	"td-alerts/app/marketdata/domain"
	"td-alerts/app/marketdata/service"
)

// bodyFetcher answers every call with one body.
type bodyFetcher struct {
	body string
	reqs []domain.Request
}

func (f *bodyFetcher) Fetch(_ context.Context, req domain.Request) (domain.Response, error) {
	f.reqs = append(f.reqs, req)
	return domain.Response{Body: []byte(f.body), Credits: domain.NoCredits}, nil
}

func TestIntradayParsesRowsOldestFirstAtWarmupPriority(t *testing.T) {
	f := &bodyFetcher{body: `{"meta":{},"values":[
		{"datetime":"2026-12-12 09:47:00","open":"3","high":"4","low":"2","close":"3.5"},
		{"datetime":"2026-12-12 09:46:00","open":"1","high":"2","low":"0.5","close":"1.5"}],"status":"ok"}`}
	fc := newFakeClock()
	s := newService(t, 5, f, fc)
	got, err := s.Intraday(context.Background(), "BTC/USD", "1min", 7000)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bars) != 2 || !got.Bars[0].Start.Equal(time.Date(2026, 12, 12, 9, 46, 0, 0, time.UTC)) ||
		got.Bars[1].Close != 3.5 || got.Bars[0].Low != 0.5 {
		t.Fatalf("bars %+v", got.Bars)
	}
	if !got.Sent.Equal(fc.clock().Now()) {
		t.Fatalf("sent %v", got.Sent)
	}
	r := f.reqs[0]
	if r.Priority != domain.Warmup || r.Endpoint != "time_series" || r.Params["outputsize"] != "5000" ||
		r.Params["interval"] != "1min" || r.Params["symbol"] != "BTC/USD" {
		t.Fatalf("request %+v", r)
	}
}

func TestIntradayRejectsBadRows(t *testing.T) {
	for name, body := range map[string]string{
		"datetime": `{"values":[{"datetime":"12/12/2026","open":"1","high":"1","low":"1","close":"1"}]}`,
		"price":    `{"values":[{"datetime":"2026-12-12 09:46:00","open":"x","high":"1","low":"1","close":"1"}]}`,
		"order": `{"values":[{"datetime":"2026-12-12 09:46:00","open":"1","high":"1","low":"1","close":"1"},
			{"datetime":"2026-12-12 09:47:00","open":"1","high":"1","low":"1","close":"1"}]}`,
	} {
		s := newService(t, 5, &bodyFetcher{body: body}, newFakeClock())
		if _, err := s.Intraday(context.Background(), "X", "1min", 10); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestIntradaySentIsAfterTheWaitForCredits: the time a request went out, not when it was asked
// for, is what proves a missing bar (stream warm-up); a wait for credits proves nothing.
func TestIntradaySentIsAfterTheWaitForCredits(t *testing.T) {
	fc := newFakeClock()
	s := newService(t, 1, &bodyFetcher{body: `{"values":[]}`}, fc)
	if _, err := s.Intraday(context.Background(), "A", "1min", 10); err != nil {
		t.Fatal(err)
	}
	type result struct {
		got service.IntradayBars
		err error
	}
	done := make(chan result, 1)
	go func() {
		got, err := s.Intraday(context.Background(), "B", "1min", 10)
		done <- result{got, err}
	}()
	eventually(t, "the second call waits for credits", func() bool { return s.Limiter().Waiting() == 1 })
	asked := fc.clock().Now()
	fc.NextMinute()
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if !r.got.Sent.After(asked) || !r.got.Sent.Equal(fc.clock().Now()) {
		t.Fatalf("sent %v, asked %v, now %v", r.got.Sent, asked, fc.clock().Now())
	}
}

func TestIntradayAgainstTheStub(t *testing.T) {
	// 09:31:30 on the recording's clock: 09:30 is published only from 09:31:20 on, at the earliest.
	now := time.Date(2026, 12, 12, 9, 31, 30, 0, time.UTC)
	c, _ := stubClient(t, 10, func() time.Time { return now })
	s := newService(t, 10, c, newFakeClock())
	got, err := s.Intraday(context.Background(), "EUR/USD", "5min", 600)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Bars) != 600 {
		t.Fatalf("%d bars", len(got.Bars))
	}
	// The newest is the open 09:30 bar (built from the published minutes), in UTC (no 11 h forex shift).
	last := got.Bars[len(got.Bars)-1]
	if !last.Start.Equal(time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)) && !last.Start.Equal(time.Date(2026, 12, 12, 9, 25, 0, 0, time.UTC)) {
		t.Fatalf("newest bar %v", last.Start)
	}
	// A symbol the API has no data for has an empty history, not an error.
	if got, err := s.Intraday(context.Background(), "NOPE/XX", "1min", 10); err != nil || len(got.Bars) != 0 {
		t.Fatalf("unknown symbol: %v %v", got, err)
	}
}
