package tdstub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// newStub joins both halves over the recorded samples with one shift, as Run does.
func newStub(t *testing.T, now func() time.Time) (*httptest.Server, time.Duration) {
	t.Helper()
	sm := loadTestSamples(t)
	wsSrc, err := LoadWSSource(samplesDir)
	if err != nil {
		t.Fatal(err)
	}
	shift := ComputeShift(now(), sm.RecordingEnd())
	rest, err := New(Config{Samples: sm, Shift: shift, Now: now, Logger: discardLogger()})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := NewWSServer(WSConfig{Source: wsSrc, Shift: shift, Now: now, TickMin: 50 * time.Millisecond, TickMax: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(Mount(rest, ws))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { ws.DropAll() })
	return ts, shift
}

func httpGetJSON(t *testing.T, url string) map[string]any {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "apikey test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var doc map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func subscribeAndRead(t *testing.T, ts *httptest.Server, symbol string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+WSPath+"?apikey=test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.CloseNow() }()
	msg := `{"action":"subscribe","params":{"symbols":"` + symbol + `"}}`
	if err := c.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		t.Fatal(err)
	}
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		if m["event"] == "price" {
			return m
		}
	}
}

// TestStubServesBothHalvesOnOnePort GETs a time series and streams a price from the same server.
func TestStubServesBothHalvesOnOnePort(t *testing.T) {
	ts, shift := newStub(t, time.Now)
	doc := httpGetJSON(t, ts.URL+"/time_series?symbol=BTC/USD&interval=1min&outputsize=2&timezone=UTC")
	if rows, _ := doc["values"].([]any); len(rows) != 2 {
		t.Fatalf("time series: %v", doc)
	}
	if shift == 0 {
		t.Fatal("expected a non-zero shift")
	}
	if p := subscribeAndRead(t, ts, "BTC/USD"); p["symbol"] != "BTC/USD" {
		t.Fatalf("price: %v", p)
	}
}

// TestTickPriceMatchesRESTClose: with one shift for both halves, the last tick of a minute equals the
// close of the REST 1min bar of that minute.
func TestTickPriceMatchesRESTClose(t *testing.T) {
	sm := loadTestSamples(t)
	wsSrc, err := LoadWSSource(samplesDir)
	if err != nil {
		t.Fatal(err)
	}
	now := sm.RecordingEnd().Add(3 * time.Hour)
	ts, shift := newStub(t, func() time.Time { return now })
	insts := resolveWSInstruments(wsSrc)
	for _, symbol := range []string{"BTC/USD", "EUR/USD"} {
		in := insts[symbol]
		if in == nil || in.factor != 1 {
			t.Fatalf("%s has no recorded 1min series", symbol)
		}
		// The first tick of the minute M+1 that still belongs to M, after the publication of M's bar.
		m := RecordedTime(now, shift).Truncate(time.Minute).Add(-5 * time.Minute).Add(shift) // shifted minute M
		at := m.Add(time.Minute + time.Millisecond)
		// A tick emitted just after the minute turned, before the new minute reached the feed, carries M.
		var tickTS int64
		var price float64
		for i := range 200 {
			tickTS, price = tickAt(in, at.Add(time.Duration(i)*time.Minute), shift, 30*time.Second)
			if tickTS == m.Add(time.Duration(i)*time.Minute).Unix() {
				m = m.Add(time.Duration(i) * time.Minute)
				break
			}
		}
		if tickTS != m.Unix() {
			t.Fatalf("%s: found no tick carrying a past minute", symbol)
		}
		doc := httpGetJSON(t, ts.URL+"/time_series?symbol="+symbol+"&interval=1min&outputsize=30&timezone=UTC")
		want := ""
		for _, r := range doc["values"].([]any) {
			row := r.(map[string]any)
			if row["datetime"] == m.Format(dateTimeLayout) {
				want, _ = row["close"].(string)
			}
		}
		if want == "" {
			t.Fatalf("%s: REST has no 1min bar at %s", symbol, m.Format(dateTimeLayout))
		}
		got, _ := strconv.ParseFloat(want, 64)
		if price != got {
			t.Errorf("%s minute %s: tick price %v, REST close %s", symbol, m.Format(dateTimeLayout), price, want)
		}
	}
}
