package flood

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

type frame struct {
	id             uint64
	ruleID, symbol string
	fireNo, n      uint64
	up             bool
	recv           int64
	tickSymbol     string
}

// TestCollectResumesAfterADrop cuts the stream at random bytes: whatever was not
// reported must come again on the next connection.
func TestCollectResumesAfterADrop(t *testing.T) {
	const frames = 200
	want := make([]frame, frames)
	wire := make([]string, frames)
	for i := range want {
		f := frame{uint64(i + 1), fmt.Sprintf(`r"%d\`, i), "EUR/USD", uint64(i + 2), uint64(i + 3), i%3 == 0, int64(i + 4), ""}
		tickSymbol := ""
		if i%4 == 0 {
			f.tickSymbol, tickSymbol = "MSFT", `"tick_symbol":"MSFT",`
		}
		want[i] = f
		dir := map[bool]string{true: "up", false: "down"}[f.up]
		wire[i] = fmt.Sprintf("id: %d\ndata: "+
			`{"rule_id":%q,"owner":"\"n\":9}","symbol":%q,"series":{"kind":"sma","n":77,"x":["}"]},"value":null,"recv_ns":%d,"n":%d,%s"dir":%q,"fire_no":%d,"emit_ns":1}`+
			"\n\n", f.id, f.ruleID, f.symbol, f.recv, f.n, tickSymbol, dir, f.fireNo)
		if i%10 == 0 {
			wire[i] = ": heartbeat\n\n" + wire[i]
		}
	}
	rng := rand.New(rand.NewPCG(1, 1))
	connections := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connections++
		from := 0
		if last := r.Header.Get("Last-Event-ID"); last != "" {
			from, _ = strconv.Atoi(last)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		rest := strings.Join(wire[from:], "")
		cut := 1 + rng.IntN(8_000)
		if cut >= len(rest) {
			_, _ = w.Write([]byte(rest))
			return
		}
		_, _ = w.Write([]byte(rest[:cut]))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()

	var got []frame
	last := ""
	for {
		var err error
		last, err = Collect(t.Context(), server.Client(), server.URL, last, func(id uint64, ruleID, symbol, tickSymbol []byte, fireNo, n uint64, up bool, recv int64) {
			got = append(got, frame{id, string(ruleID), string(symbol), fireNo, n, up, recv, string(tickSymbol)})
		})
		if err == nil {
			break
		}
		if connections > 10*frames {
			t.Fatalf("no progress: %v", err)
		}
	}
	if last != strconv.Itoa(frames) || connections < 2 {
		t.Errorf("last id %q after %d connections", last, connections)
	}
	if len(got) != len(want) {
		t.Fatalf("%d frames, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("frame %d: %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestCollectStopsWhenItCannotVouchForTheStream(t *testing.T) {
	const good = "id: 41\ndata: {\"rule_id\":\"r\",\"symbol\":\"A\",\"recv_ns\":1,\"n\":1,\"dir\":\"up\",\"fire_no\":1}\n\n"
	tests := []struct {
		name, stream, last string
		resync             bool
	}{
		{"resync", good + "id: 90\nevent: resync\ndata: {}\n\n", "90", true},
		{"resync without id or data", good + "event: resync\n\n", "41", true},
		{"unknown event", good + "id: 42\nevent: other\ndata: {}\n\n", "41", false},
		{"end inside a frame", good + strings.TrimSuffix(good, "\n"), "41", false},
		{"id without a firing", good + "id: 42\n\n", "41", false},
		{"field missing", good + "id: 42\ndata: {\"rule_id\":\"r\",\"symbol\":\"A\",\"recv_ns\":1,\"n\":1,\"dir\":\"up\"}\n\n", "41", false},
		{"broken payload", good + "id: 42\ndata: {\"rule_id\":\"r\n\n", "41", false},
		{"no id", good + "data: {\"rule_id\":\"r\",\"symbol\":\"A\",\"recv_ns\":1,\"n\":1,\"dir\":\"up\",\"fire_no\":1}\n\n", "41", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.stream))
			}))
			defer server.Close()
			last, err := Collect(t.Context(), server.Client(), server.URL, "7", func(uint64, []byte, []byte, []byte, uint64, uint64, bool, int64) {})
			if err == nil || last != tt.last {
				t.Errorf("last id %q, error %v", last, err)
			}
			if _, ok := errors.AsType[*ResyncError](err); ok != tt.resync {
				t.Errorf("error %v, resync = %v", err, ok)
			}
		})
	}
}
