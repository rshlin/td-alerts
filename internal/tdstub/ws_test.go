package tdstub

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// testWSSource has BTC/USD and EUR/USD series ending at a fixed time and n synthetic
// forex pairs (no series of their own) named P000/USD, P001/USD, ...
func testWSSource(n int) *WSSource {
	end := time.Date(2026, 12, 12, 9, 47, 0, 0, time.UTC)
	mk := func(start, step float64, dec int) *WSSeries {
		s := &WSSeries{Decimals: dec}
		for i := 3000; i >= 0; i-- {
			o := start + step*float64(i%7)
			s.Bars = append(s.Bars, WSBar{Time: end.Add(-time.Duration(i) * time.Minute), Open: o, High: o + step*3, Low: o - step, Close: o + step*2})
		}
		return s
	}
	src := &WSSource{
		Series: map[string]*WSSeries{"BTC/USD": mk(47000, 5, 2), "EUR/USD": mk(1.07, 0.0001, 5)},
		Instruments: []WSInstrument{
			{Symbol: "BTC/USD", Exchange: "Binance", Type: "DIGITAL_CURRENCY", CurrencyBase: "Bitcoin", CurrencyQuote: "US Dollar"},
			{Symbol: "EUR/USD", Exchange: "PHYSICAL CURRENCY", Type: "PHYSICAL_CURRENCY", CurrencyBase: "Euro", CurrencyQuote: "US Dollar"},
		},
	}
	for i := range n {
		src.Instruments = append(src.Instruments, WSInstrument{Symbol: fmt.Sprintf("P%03d/USD", i), Exchange: "PHYSICAL CURRENCY", Type: "PHYSICAL_CURRENCY"})
	}
	return src
}

type wsHarness struct {
	t   *testing.T
	srv *WSServer
	ts  *httptest.Server
}

func newWSHarness(t *testing.T, cfg WSConfig) *wsHarness {
	t.Helper()
	if cfg.Source == nil {
		cfg.Source = testWSSource(0)
	}
	if cfg.Shift == 0 { // the stub process computes one shift; tests use the same rule
		now := time.Now()
		if cfg.Now != nil {
			now = cfg.Now()
		}
		cfg.Shift = ComputeShift(now, cfg.Source.Series["EUR/USD"].Bars[len(cfg.Source.Series["EUR/USD"].Bars)-1].Time)
	}
	srv, err := NewWSServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() { srv.DropAll() })
	return &wsHarness{t: t, srv: srv, ts: ts}
}

func (h *wsHarness) dial(key string) *websocket.Conn {
	h.t.Helper()
	url := "ws" + strings.TrimPrefix(h.ts.URL, "http") + WSPath + "?apikey=" + key
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	c.SetReadLimit(1 << 22)
	h.t.Cleanup(func() { _ = c.CloseNow() })
	return c
}

func (h *wsHarness) fault(body string) map[string]any {
	h.t.Helper()
	resp, err := http.Post(h.ts.URL+WSFaultPath, "application/json", strings.NewReader(body))
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("fault status %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func readMsg(c *websocket.Conn, d time.Duration) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, b, err := c.Read(ctx)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, json.Unmarshal(b, &m)
}

// readEvent skips messages of other events (ticks, heartbeats) until one of event arrives.
func readEvent(t *testing.T, c *websocket.Conn, event string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, err := readMsg(c, time.Until(deadline))
		if err != nil {
			t.Fatalf("waiting for %s: %v", event, err)
		}
		if m["event"] == event {
			return m
		}
	}
	t.Fatalf("no %s event", event)
	return nil
}

func send(t *testing.T, c *websocket.Conn, action string, symbols ...string) {
	t.Helper()
	body := map[string]any{"action": action}
	if symbols != nil {
		body["params"] = map[string]any{"symbols": strings.Join(symbols, ",")}
	}
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func syms(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("P%03d/USD", i)
	}
	return out
}

func list(m map[string]any, key string) []any {
	l, _ := m[key].([]any)
	return l
}

func TestWSSubscribeShapesAndTicks(t *testing.T) {
	h := newWSHarness(t, WSConfig{TickMin: 10 * time.Millisecond, TickMax: 20 * time.Millisecond})
	c := h.dial("k")
	send(t, c, "subscribe", "BTC/USD", "EUR/USD", "NOPE/XXX")
	st := readEvent(t, c, "subscribe-status")
	want := `{"event":"subscribe-status","status":"warning",
	 "success":[{"symbol":"BTC/USD","exchange":"Binance","type":"DIGITAL_CURRENCY"},{"symbol":"EUR/USD","exchange":"PHYSICAL CURRENCY","type":"PHYSICAL_CURRENCY"}],
	 "fails":[{"symbol":"NOPE/XXX"}]}`
	var w map[string]any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(st, w) {
		t.Fatalf("subscribe-status = %v", st)
	}

	now := time.Now()
	seen := map[string]int{}
	for seen["BTC/USD"] < 5 || seen["EUR/USD"] < 5 {
		p := readEvent(t, c, "price")
		sym := p["symbol"].(string)
		seen[sym]++
		ts := int64(p["timestamp"].(float64))
		if ts%60 != 0 {
			t.Fatalf("timestamp %d is not a minute start", ts)
		}
		if d := now.Unix() - ts; d < -1 || d > 125 {
			t.Fatalf("timestamp %d too far from now %d", ts, now.Unix())
		}
		if p["price"].(float64) <= 0 {
			t.Fatalf("price %v", p["price"])
		}
		_, hasExchange := p["exchange"]
		if hasExchange != (sym == "BTC/USD") {
			t.Fatalf("%s: exchange present = %v", sym, hasExchange)
		}
		for _, k := range []string{"currency_base", "currency_quote", "type"} {
			if _, ok := p[k]; !ok {
				t.Fatalf("price lacks %s: %v", k, p)
			}
		}
	}
}

func TestWSTickAtLateNewMinute(t *testing.T) {
	src := testWSSource(1)
	insts := resolveWSInstruments(src)
	in := insts["EUR/USD"]
	m := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for lateDelay(in.Symbol, m, 4*time.Second) < 100*time.Millisecond {
		m = m.Add(time.Minute)
	}
	d := lateDelay(in.Symbol, m, 4*time.Second)
	if d > 4*time.Second {
		t.Fatalf("delay %v exceeds 4s", d)
	}
	if ts, _ := tickAt(in, m.Add(time.Millisecond), time.Hour, 4*time.Second); ts != m.Add(-time.Minute).Unix() {
		t.Fatalf("early tick carries %d, want previous minute", ts)
	}
	if ts, _ := tickAt(in, m.Add(d+time.Millisecond), time.Hour, 4*time.Second); ts != m.Unix() {
		t.Fatalf("late tick carries %d, want the new minute", ts)
	}
	bt := insts["BTC/USD"]
	for i := range 40 {
		if lateDelay(bt.Symbol, m.Add(time.Duration(i)*time.Minute), 4*time.Second/4) > time.Second {
			t.Fatal("digital delay above 1s")
		}
	}
}

func TestWSTickPriceFollowsShiftedSeries(t *testing.T) {
	src := testWSSource(0)
	insts := resolveWSInstruments(src)
	in := insts["EUR/USD"]
	now := time.Date(2026, 12, 12, 21, 0, 30, 0, time.UTC)
	shift := ComputeShift(now, src.Series["EUR/USD"].Bars[len(src.Series["EUR/USD"].Bars)-1].Time)
	for i := range 50 {
		at := now.Add(time.Duration(i) * 700 * time.Millisecond)
		ts, p := tickAt(in, at, shift, time.Millisecond)
		b := in.series.bar(time.Unix(ts, 0).UTC().Add(-shift))
		if p < b.Low-1e-9 || p > b.High+1e-9 {
			t.Fatalf("price %v outside bar %+v", p, b)
		}
	}
}

func TestWSKeyLimitAcrossConnections(t *testing.T) {
	h := newWSHarness(t, WSConfig{Source: testWSSource(700), TickMin: time.Hour})
	a, b := h.dial("k"), h.dial("k")
	send(t, a, "subscribe", syms(5)...)
	if st := readEvent(t, a, "subscribe-status"); st["status"] != "ok" || len(list(st, "success")) != 5 || len(list(st, "fails")) != 0 {
		t.Fatalf("first subscribe: %v", st)
	}
	send(t, b, "subscribe", append(syms(600)[5:], "NOPE/XXX")...)
	st := readEvent(t, b, "subscribe-status")
	if st["status"] != "warning" || len(list(st, "success")) != 495 || len(list(st, "fails")) != 101 {
		t.Fatalf("second subscribe: status %v, %d ok, %d fails", st["status"], len(list(st, "success")), len(list(st, "fails")))
	}
	fails := list(st, "fails")
	first := fails[0].(map[string]any)
	if first["message"] == nil || !strings.HasPrefix(first["message"].(string), "Unfortunately, no credits are left to subscribe to any new symbols.") {
		t.Fatalf("limit fail lacks the recorded text: %v", first)
	}
	last := fails[len(fails)-1].(map[string]any)
	if last["symbol"] != "NOPE/XXX" || last["message"] != nil || last["exchange"] != nil {
		t.Fatalf("unknown symbol fail: %v", last)
	}
	// Another key has its own budget.
	o := h.dial("other")
	send(t, o, "subscribe", "EUR/USD")
	if st := readEvent(t, o, "subscribe-status"); st["status"] != "ok" {
		t.Fatalf("other key: %v", st)
	}
}

func TestWSDelayedReleaseAfterDrop(t *testing.T) {
	h := newWSHarness(t, WSConfig{KeyLimit: 3, ReleaseDelay: 400 * time.Millisecond, Source: testWSSource(10), TickMin: time.Hour})
	a := h.dial("k")
	send(t, a, "subscribe", syms(3)...)
	readEvent(t, a, "subscribe-status")
	if got := h.fault(`{"drop":true}`)["dropped"]; got != 1.0 {
		t.Fatalf("dropped = %v", got)
	}
	start := time.Now()
	b := h.dial("k")
	send(t, b, "subscribe", "P005/USD")
	if st := readEvent(t, b, "subscribe-status"); len(list(st, "fails")) != 1 {
		t.Fatalf("symbols were released at once: %v", st)
	}
	for {
		send(t, b, "subscribe", "P005/USD")
		if st := readEvent(t, b, "subscribe-status"); len(list(st, "fails")) == 0 {
			break
		}
		if time.Since(start) > 3*time.Second {
			t.Fatal("symbols never released")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if time.Since(start) < 300*time.Millisecond {
		t.Fatalf("released after only %v", time.Since(start))
	}
}

func TestWSUnsubscribeAndResetReleaseAtOnce(t *testing.T) {
	h := newWSHarness(t, WSConfig{KeyLimit: 2, Source: testWSSource(10), TickMin: time.Hour})
	c := h.dial("k")
	send(t, c, "subscribe", "P000/USD", "P001/USD", "P002/USD")
	if st := readEvent(t, c, "subscribe-status"); len(list(st, "fails")) != 1 {
		t.Fatalf("%v", st)
	}
	send(t, c, "unsubscribe", "P000/USD", "P009/USD")
	st := readEvent(t, c, "unsubscribe-status")
	if len(list(st, "success")) != 1 || len(list(st, "fails")) != 1 {
		t.Fatalf("%v", st)
	}
	send(t, c, "subscribe", "P002/USD")
	if st := readEvent(t, c, "subscribe-status"); st["status"] != "ok" {
		t.Fatalf("not released by unsubscribe: %v", st)
	}
	send(t, c, "reset")
	if m := readEvent(t, c, "reset"); m["status"] != "ok" {
		t.Fatalf("%v", m)
	}
	send(t, c, "subscribe", "P003/USD", "P004/USD")
	if st := readEvent(t, c, "subscribe-status"); st["status"] != "ok" {
		t.Fatalf("not released by reset: %v", st)
	}
}

func TestWSEventLimitPerConnection(t *testing.T) {
	h := newWSHarness(t, WSConfig{EventLimit: 3, TickMin: time.Hour})
	c, other := h.dial("k"), h.dial("k")
	for range 3 {
		send(t, c, "subscribe", "EUR/USD")
		readEvent(t, c, "subscribe-status")
	}
	send(t, c, "subscribe", "EUR/USD")
	if m := readEvent(t, c, "error"); m["status"] != "error" {
		t.Fatalf("%v", m)
	}
	send(t, other, "subscribe", "EUR/USD") // the limit is per connection
	readEvent(t, other, "subscribe-status")
}

func TestWSHeartbeatIsAnswered(t *testing.T) {
	h := newWSHarness(t, WSConfig{TickMin: time.Hour})
	c := h.dial("k")
	send(t, c, "heartbeat")
	if m := readEvent(t, c, "heartbeat"); m["status"] != "ok" {
		t.Fatalf("%v", m)
	}
}

func TestWSMissingAPIKeyRefused(t *testing.T) {
	h := newWSHarness(t, WSConfig{})
	resp, err := http.Get(h.ts.URL + WSPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestWSSymbolsAsJSONArray(t *testing.T) {
	h := newWSHarness(t, WSConfig{TickMin: time.Hour})
	c := h.dial("k")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Write(ctx, websocket.MessageText, []byte(`{"action":"subscribe","params":{"symbols":["BTC/USD","EUR/USD"]}}`)); err != nil {
		t.Fatal(err)
	}
	if st := readEvent(t, c, "subscribe-status"); len(list(st, "success")) != 2 {
		t.Fatalf("%v", st)
	}
}

func TestWSFaultSilence(t *testing.T) {
	h := newWSHarness(t, WSConfig{TickMin: 10 * time.Millisecond, TickMax: 20 * time.Millisecond})
	c := h.dial("k")
	send(t, c, "subscribe", "EUR/USD")
	arrivals := make(chan time.Time, 1000)
	go func() {
		for {
			if _, _, err := c.Read(context.Background()); err != nil {
				return
			}
			arrivals <- time.Now()
		}
	}()
	<-arrivals
	h.fault(`{"silent_seconds":0.6}`)
	send(t, c, "heartbeat")                              // not answered during the silence either
	silentFrom := time.Now().Add(100 * time.Millisecond) // allow for messages in flight
	silentTo := silentFrom.Add(400 * time.Millisecond)
	deadline := time.After(3 * time.Second)
	resumed := false
	for !resumed {
		select {
		case at := <-arrivals:
			if at.After(silentFrom) && at.Before(silentTo) {
				t.Fatalf("message arrived during silence at +%v", at.Sub(silentFrom))
			}
			resumed = at.After(silentTo)
		case <-deadline:
			t.Fatal("messages did not resume after silence")
		}
	}
}

func TestWSFaultSilenceCanBeCleared(t *testing.T) {
	h := newWSHarness(t, WSConfig{})
	c := h.dial("k")
	h.fault(`{"silent_seconds":60}`)
	h.fault(`{"silent_seconds":0}`)
	send(t, c, "heartbeat")
	readEvent(t, c, "heartbeat")
}

func TestWSFaultDropClosesConnections(t *testing.T) {
	h := newWSHarness(t, WSConfig{})
	a, b := h.dial("k"), h.dial("k")
	if got := h.fault(`{"drop":true}`)["dropped"]; got != 2.0 {
		t.Fatalf("dropped = %v", got)
	}
	for _, c := range []*websocket.Conn{a, b} {
		if _, err := readMsg(c, 2*time.Second); err == nil {
			t.Fatal("connection still open")
		}
	}
	resp, err := http.Get(h.ts.URL + WSFaultPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET fault: %d", resp.StatusCode)
	}
}

// The recorded first subscribe-status must be reproduced exactly from the samples.
func TestWSSubscribeStatusMatchesRecording(t *testing.T) {
	dir := os.Getenv("TDALERTS_SAMPLES")
	if dir == "" {
		dir = "../../testdata/twelvedata"
	}
	rec := dir + "/stream/ticks.ndjson"
	f, err := os.Open(rec)
	if err != nil {
		t.Skipf("samples not available (%v); set TDALERTS_SAMPLES", err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	if !sc.Scan() {
		t.Fatal("empty recording")
	}
	var line struct {
		Message map[string]any `json:"message"`
	}
	if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	src, err := LoadWSSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	h := newWSHarness(t, WSConfig{Source: src, TickMin: time.Hour})
	c := h.dial("k")
	send(t, c, "subscribe", "BTC/USD", "ETH/USD", "EUR/USD", "GBP/USD", "AAPL", "NOPE/XXX")
	got := readEvent(t, c, "subscribe-status")
	if !reflect.DeepEqual(got, line.Message) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(line.Message)
		t.Fatalf("got  %s\nwant %s", bytes.TrimSpace(g), bytes.TrimSpace(w))
	}

	// The recorded 1500-symbol subscription: 500 succeed (the recording has 495 because 5 were already subscribed), the rest fail.
	lf, err := os.Open(dir + "/stream/large_subscription.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lf.Close() }()
	lsc := bufio.NewScanner(lf)
	lsc.Buffer(make([]byte, 1<<20), 1<<26)
	lsc.Scan()
	var big struct {
		Message struct {
			Success []struct{ Symbol string } `json:"success"`
			Fails   []map[string]any          `json:"fails"`
		} `json:"message"`
	}
	if err := json.Unmarshal(lsc.Bytes(), &big); err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, e := range big.Message.Success {
		all = append(all, e.Symbol)
	}
	for _, e := range big.Message.Fails {
		all = append(all, e["symbol"].(string))
	}
	h2 := newWSHarness(t, WSConfig{Source: src, TickMin: time.Hour})
	d := h2.dial("k")
	send(t, d, "subscribe", all...)
	st := readEvent(t, d, "subscribe-status")
	// Our fails start 5 symbols later than the recording (it had 5 subscribed already);
	// the object for the same symbol must be identical.
	if f := list(st, "fails"); len(f) > 0 {
		for _, rec := range big.Message.Fails {
			if rec["symbol"] == f[0].(map[string]any)["symbol"] {
				if !reflect.DeepEqual(f[0], rec) {
					t.Fatalf("limit fail %v, recorded %v", f[0], rec)
				}
			}
		}
	}
	if len(list(st, "success")) != 500 || len(list(st, "fails")) != len(all)-500 || st["status"] != "warning" {
		t.Fatalf("1500 symbols: %d ok, %d fails", len(list(st, "success")), len(list(st, "fails")))
	}
}

func TestWSRejectsBadShift(t *testing.T) {
	for _, sh := range []time.Duration{-time.Hour, 90 * time.Minute} {
		if _, err := NewWSServer(WSConfig{Source: testWSSource(0), Shift: sh}); err == nil {
			t.Errorf("shift %v accepted", sh)
		}
	}
}
