package flood

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"td-alerts/internal/oracle"
	"td-alerts/internal/race"
)

func TestReplayIsWhatWasSent(t *testing.T) {
	g := New(Config{
		Seed: 7, Symbols: 5, Ticks: 20_000, Skew: 0.5, GapProb: 0.01, TSStep: 300 * time.Millisecond,
		Late: 0.1, Duplicate: 0.05,
	})
	replay := map[string][]oracle.Tick{}
	for symbol, ticks := range g.Replay() {
		replay[symbol] = ticks
	}
	band := map[string]map[float64]bool{}
	for _, s := range g.Symbols() {
		band[s.Name] = map[float64]bool{}
		for step := range Steps {
			band[s.Name][s.Price(step)] = true
		}
	}

	places := g.Places()
	sent := map[string]int{}
	total, gaps, late, duplicates := 0, 0, 0, 0
	buf := make([]byte, 4*MaxMessage+17)
	for done := false; !done; {
		var n int
		n, done = g.Fill(buf)
		for line := range bytes.Lines(buf[:n]) {
			var m struct {
				Event, Symbol, Currency, Exchange, Type string

				Timestamp int64
				Price     json.Number
				DayVolume json.Number `json:"day_volume"`
				N         uint64
			}
			if err := json.Unmarshal(line, &m); err != nil || line[len(line)-1] != '\n' {
				t.Fatalf("not a whole message: %q (%v)", line, err)
			}
			if m.Event != "price" || m.Currency == "" || m.Exchange == "" || m.Type == "" {
				t.Fatalf("unexpected shape: %s", line)
			}
			price, err := strconv.ParseFloat(m.Price.String(), 64)
			if err != nil {
				t.Fatal(err)
			}
			volume, err := strconv.ParseFloat(m.DayVolume.String(), 64)
			if err != nil {
				t.Fatal(err)
			}
			i := sent[m.Symbol]
			if i >= len(replay[m.Symbol]) {
				t.Fatalf("%s: more ticks than in the replay", m.Symbol)
			}
			want := replay[m.Symbol][i]
			if place := places[m.Symbol][i]; place != uint32(total) {
				t.Fatalf("message %d is at place %d", total, place)
			}
			if math.Float64bits(price) != math.Float64bits(want.Price) || volume != want.DayVolume ||
				want.Recv != int64(total) || m.N != want.N || m.N != uint64(i+1) || m.Timestamp*1e9 != want.TS {
				t.Fatalf("sent %s, replay %+v", line, want)
			}
			if !band[m.Symbol][price] {
				t.Fatalf("%s: %v is not a price of the symbol", m.Symbol, price)
			}
			var previous oracle.Tick
			if i > 0 {
				previous = replay[m.Symbol][i-1]
			}
			steps := firstSecond + int64(total)*3/10 - m.Timestamp
			switch {
			case volume == previous.DayVolume && price == previous.Price && want.TS == previous.TS:
				duplicates++
			case volume <= previous.DayVolume:
				t.Fatalf("%s: day_volume did not grow", m.Symbol)
			case steps == 1 || steps == 2:
				late++
			case steps != 0:
				t.Fatalf("%s is %d s late", line, steps)
			}
			if i > 0 {
				if step := g.Symbols()[0].Price(1) - g.Symbols()[0].Price(0); m.Symbol == g.Symbols()[0].Name &&
					math.Abs(price-previous.Price) > 10*step {
					gaps++
				}
			}
			sent[m.Symbol]++
			total++
		}
	}
	if total != 20_000 || len(sent) != 5 {
		t.Errorf("%d ticks of %d symbols", total, len(sent))
	}
	first := sent[g.Symbols()[0].Name]
	if first < 9_500 || first > 10_500 {
		t.Errorf("%d ticks of the first symbol, want about half", first)
	}
	if late < 1_800 || late > 2_200 || duplicates < 900 || duplicates > 1_100 {
		t.Errorf("%d late ticks and %d duplicates, want about 2000 and 1000", late, duplicates)
	}
	if gaps < 50 || gaps > 150 {
		t.Errorf("%d gaps in %d ticks, want about 1%%", gaps, first)
	}
}

func TestPartsSplitTheFloodBySymbol(t *testing.T) {
	const parts = 3
	cfg := Config{
		Seed: 3, Symbols: 7, Ticks: 5_000, Rate: 1_000_000, GapProb: 0.01, TSStep: 300 * time.Millisecond,
		Late: 0.1, Duplicate: 0.1,
	}
	// bySymbol returns the messages of each symbol in order.
	bySymbol := func(cfg Config) map[string]string {
		g := New(cfg)
		lines := map[string]string{}
		buf := make([]byte, 4*MaxMessage)
		for done := false; !done; {
			var n int
			n, done = g.Fill(buf)
			if n == 0 && !done {
				t.Fatal("Fill returned nothing before the end")
			}
			for line := range bytes.Lines(buf[:n]) {
				symbol := string(line[len(`{"event":"price","symbol":"`):][:5])
				lines[symbol] += string(line)
			}
		}
		return lines
	}
	whole := bySymbol(cfg)
	cfg.Parts = parts
	seen := 0
	for cfg.Part = range parts {
		for symbol, lines := range bySymbol(cfg) {
			seen++
			if lines != whole[symbol] {
				t.Errorf("part %d: the messages of %s differ from those of the whole flood", cfg.Part, symbol)
			}
		}
	}
	if seen != cfg.Symbols {
		t.Errorf("the parts have %d symbols, want %d", seen, cfg.Symbols)
	}
}

func TestRateCatchesUpAfterAStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := New(Config{Symbols: 1, Ticks: 5_001, Rate: 1_000})
		buf := make([]byte, 64*MaxMessage)
		start := time.Now()
		g.Fill(buf)
		time.Sleep(2 * time.Second)
		for done := false; !done; {
			_, done = g.Fill(buf)
		}
		if took := time.Since(start); took < 5*time.Second || took > 5*time.Second+time.Millisecond {
			t.Errorf("took %v, want 5s", took)
		}
		// Message 1 was due after 1 ms and written after 2 s.
		if lag := g.MaxLag(); lag != 1999*time.Millisecond {
			t.Errorf("maximum lag %v, want 1.999s", lag)
		}
	})
}

func TestFillDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	g := New(Config{Symbols: 100, Ticks: math.MaxInt, GapProb: 0.01, TSStep: time.Millisecond, Late: 0.1, Duplicate: 0.1})
	buf := make([]byte, 64<<10)
	if n := testing.AllocsPerRun(100, func() { g.Fill(buf) }); n != 0 {
		t.Errorf("%v allocations per call, want 0", n)
	}
}

func BenchmarkFill(b *testing.B) {
	g := New(Config{Symbols: 100, Ticks: math.MaxInt, GapProb: 0.001, TSStep: time.Millisecond})
	buf := make([]byte, 256<<10)
	written, messages := 0, 0
	for b.Loop() {
		n, _ := g.Fill(buf)
		written += n
		messages += bytes.Count(buf[:n], []byte{'\n'})
	}
	b.ReportMetric(float64(messages)/b.Elapsed().Seconds(), "msg/s")
	b.SetBytes(int64(written / b.N))
}
