package tdload

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The default mix is the brief's scenario: 10 000 rules of 500 users, every daily symbol covered,
// every condition valid JSON, stream rules only on live symbols and daily ones never on them.
func TestDefaultMixIsTheScenario(t *testing.T) {
	m := DefaultMix()
	live := []string{"BTC/USD", "EUR/USD", "AAA", "BBB"}
	prices := map[string]float64{"BTC/USD": 90000, "AAA": 12.5}
	rules := Rules(m, live, prices)
	if len(rules) != 10000 || m.Total() != 10000 {
		t.Fatalf("%d rules, want 10000", len(rules))
	}
	users, classes, daily := map[string]bool{}, map[string]int{}, map[string]bool{}
	for _, r := range rules {
		users[r.User] = true
		classes[r.Class]++
		var body struct {
			Symbols   []string        `json:"symbols"`
			Condition json.RawMessage `json:"condition"`
		}
		if err := json.Unmarshal(r.Body, &body); err != nil {
			t.Fatalf("%s: %v", r.Body, err)
		}
		if strings.Contains(string(body.Condition), "IV") {
			t.Fatalf("interval placeholder left in %s", body.Condition)
		}
		for _, s := range body.Symbols {
			isLive := s == "BTC/USD" || s == "EUR/USD" || s == "AAA" || s == "BBB"
			switch r.Class {
			case "stream":
				if !isLive {
					t.Fatalf("stream rule on %s", s)
				}
			case "daily", "news":
				daily[s] = true
				if !strings.Contains(string(body.Condition), `"1day"`) && !strings.Contains(string(body.Condition), `"field"`) &&
					!strings.Contains(string(body.Condition), `"news"`) {
					t.Fatalf("daily rule without a daily operand: %s", body.Condition)
				}
			case "eval":
				if !strings.HasPrefix(s, "EVAL:") {
					t.Fatalf("eval rule on %s", s)
				}
			}
		}
	}
	if len(users) != 500 {
		t.Errorf("%d users", len(users))
	}
	if len(daily) != 5000 {
		t.Errorf("%d daily symbols", len(daily))
	}
	if classes["stream"] != 6000 || classes["daily"] != 2500 || classes["news"] != 500 || classes["eval"] != 1000 {
		t.Errorf("classes %v", classes)
	}
	if !strings.Contains(string(rules[0].Body), `"symbols":["BTC/USD"]`) || !strings.Contains(string(rules[0].Body), `"value":9`) {
		t.Errorf("first level rule %s, want BTC/USD near 90000", rules[0].Body)
	}
	if strings.Contains(string(rules[3].Body), "crosses_above\",\"right\":{\"value") {
		t.Errorf("BBB has no price, yet got a level rule: %s", rules[3].Body)
	}
	if again := Rules(m, live, prices); string(again[123].Body) != string(rules[123].Body) {
		t.Error("equal mixes gave different rules")
	}
}

func TestHistogramQuantile(t *testing.T) {
	sc, err := ParseMetrics(strings.NewReader(`# HELP h x
h_bucket{le="0.01"} 50
h_bucket{le="0.1"} 90
h_bucket{le="1"} 100
h_bucket{le="+Inf"} 100
h_count 100
other 3
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ q, want float64 }{{0.5, 0.01}, {0.25, 0.005}, {0.7, 0.055}, {0.95, 0.55}} {
		got, ok := sc.HistogramQuantile("h", c.q)
		if !ok || got < c.want-1e-9 || got > c.want+1e-9 {
			t.Errorf("q%.2f = %g, %v; want %g", c.q, got, ok, c.want)
		}
	}
	if len(sc.Family("h")) != 5 {
		t.Errorf("family %v", sc.Family("h"))
	}
	empty, _ := ParseMetrics(strings.NewReader("h_bucket{le=\"1\"} 0\nh_bucket{le=\"+Inf\"} 0\n"))
	if _, ok := empty.HistogramQuantile("h", 0.5); ok {
		t.Error("an empty histogram has a quantile")
	}
}

func TestSummarise(t *testing.T) {
	var ds []time.Duration
	for i := 100; i >= 1; i-- {
		ds = append(ds, time.Duration(i)*time.Millisecond)
	}
	got := Summarise(ds)
	if got.N != 100 || got.P50 != 50*time.Millisecond || got.P95 != 95*time.Millisecond || got.P99 != 99*time.Millisecond || got.Max != 100*time.Millisecond {
		t.Errorf("%+v", got)
	}
	if (Summarise(nil) != Percentiles{}) {
		t.Error("empty sample")
	}
}
