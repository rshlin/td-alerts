package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"td-alerts/cmd/internal/service"
	"td-alerts/internal/app"
	"td-alerts/internal/domain"
	"td-alerts/internal/flood"
	"td-alerts/internal/oracle"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not in a minute: %s", what)
		}
	}
}

func get(t *testing.T, url string, into any) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
}

func post(t *testing.T, url string, body []byte) []byte {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	reply, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode >= 300 {
		t.Fatalf("POST %s: %s %s %v", url, resp.Status, reply, err)
	}
	return reply
}

// TestFeedMatchesOracle runs the flood and the engine over real sockets: the feed on one
// side, rules and alerts over HTTP on the other.
func TestFeedMatchesOracle(t *testing.T) {
	for _, tt := range []struct {
		path, feed, framing string
		connections         int
	}{
		{"/ws", "ws", "websocket", 3},
		{"/stream", "http", "ndjson", 2},
		{"/sse", "http", "sse", 1},
	} {
		t.Run(tt.framing, func(t *testing.T) {
			const ticks = 200_000
			results := make(chan result, 1)
			source := httptest.NewServer(newServer(flood.Config{
				Seed: 3, Symbols: 50, Ticks: ticks, Skew: 0.2, GapProb: 0.05, TSStep: 20 * time.Millisecond,
				Parts: tt.connections,
			}, 0, func(r result) { results <- r }).handler())
			defer source.Close()

			settings, err := app.LoadSettings()
			if err != nil {
				t.Fatal(err)
			}
			settings.HTTPAddr, settings.RulesDB = "127.0.0.1:0", filepath.Join(t.TempDir(), "rules.db")
			settings.Feed, settings.Framing, settings.FeedConnections = tt.feed, tt.framing, tt.connections
			settings.FeedURL = app.NewSecret(source.URL + tt.path)
			if tt.feed == "ws" {
				settings.FeedURL = app.NewSecret("ws" + strings.TrimPrefix(source.URL, "http") + tt.path)
			}
			settings.FeedSubscribe, settings.FeedHeartbeat = app.NewSecret("hello"), app.NewSecret("beat")
			settings.FeedHeartbeatEvery = time.Millisecond
			s, err := service.New(settings)
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			stopped := make(chan error, 1)
			go func() { stopped <- s.Run(ctx) }()

			var cfg flood.Config
			get(t, source.URL+"/params", &cfg)
			g := flood.New(cfg)
			rules := createRules(t, "http://"+s.Addr(), g)
			alerts := collect(t, "http://"+s.Addr())
			post(t, source.URL+"/run", nil)

			eventually(t, "all ticks evaluated", func() bool { return s.Engine.Stats().Ticks >= ticks })
			if r := <-results; r.Lost != 0 {
				t.Errorf("%d connections were lost", r.Lost)
			}
			// The feed connects again after the run. The stop has to end its silent reads.
			eventually(t, "reconnected", func() bool {
				st := s.Engine.Stats()
				return st.FeedFailures == uint64(tt.connections) && st.FeedConnected == tt.connections
			})
			stop()
			if err := <-stopped; err != nil {
				t.Error(err)
			}

			checkAlerts(t, rules, g, alerts())
			stats := s.Engine.Stats()
			if stats.Ticks != ticks || stats.Malformed != 0 || stats.WildcardOverflow != 0 || stats.FeedReadBuffer == 0 {
				t.Errorf("%+v", stats)
			}
		})
	}
}

// collect receives the alerts of u1. The returned function waits until the server has
// ended the stream.
func collect(t *testing.T, api string) (alerts func() []oracle.Fire) {
	var got []oracle.Fire
	done := make(chan error, 1)
	go func() {
		_, err := flood.Collect(t.Context(), http.DefaultClient, api+"/alerts/stream?owner=u1", "",
			func(_ uint64, ruleID, symbol, _ []byte, fireNo, n uint64, up bool, _ int64) {
				got = append(got, oracle.Fire{RuleID: string(ruleID), Symbol: string(symbol), FireNo: fireNo, N: n, Up: up})
			})
		done <- err
	}()
	return func() []oracle.Fire {
		t.Helper()
		if err := <-done; err != nil {
			t.Errorf("alert stream: %v", err)
		}
		return got
	}
}

func checkAlerts(t *testing.T, rules []oracle.Rule, g *flood.Generator, got []oracle.Fire) {
	t.Helper()
	report, err := oracle.Check(rules, g.Replay(), got)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Clean() || report.Expected < 5_000 {
		t.Errorf("%+v", report)
	}
}

// createRules creates rules of owner u1 over HTTP, before the first tick.
func createRules(t *testing.T, api string, g *flood.Generator) []oracle.Rule {
	t.Helper()
	modes := []string{"crosses", "crosses_up", "crosses_down", "is_above", "is_below"}
	rearms := []string{"once", "every", "cooldown"}
	rng := rand.New(rand.NewPCG(4, 0))
	rules := make([]oracle.Rule, 2000)
	body := make([]map[string]any, len(rules))
	for i := range rules {
		s := &g.Symbols()[rng.IntN(len(g.Symbols()))]
		r := domain.Rule{
			Owner: "u1", Symbol: s.Name, Level: s.Price(400 + rng.IntN(200)),
			Mode: domain.Mode(i % 5), Rearm: domain.Rearm(i % 3),
		}
		if i%50 == 0 {
			r.Symbol = "*"
		}
		series := map[string]any{"kind": "last"}
		if i%7 == 0 {
			r.Series = domain.SeriesSpec{Kind: domain.KindSMA, N: 5}
			series = map[string]any{"kind": "sma", "n": 5}
		}
		body[i] = map[string]any{
			"owner": r.Owner, "symbol": r.Symbol, "level": r.Level, "series": series,
			"mode": modes[r.Mode], "rearm": rearms[r.Rearm],
		}
		if r.Rearm == domain.Cooldown {
			r.Cooldown = int64(10 * time.Second)
			body[i]["cooldown_ms"] = 10_000
		}
		rules[i] = oracle.Rule{Rule: r, SeriesFromStart: true}
	}
	request, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct{ Rules []struct{ ID string } }
	if err := json.Unmarshal(post(t, api+"/rules", request), &reply); err != nil || len(reply.Rules) != len(rules) {
		t.Fatalf("%d acks, %v", len(reply.Rules), err)
	}
	for i := range rules {
		rules[i].ID = reply.Rules[i].ID
	}
	return rules
}

func TestEachRunNeedsARequestAndAllConnections(t *testing.T) {
	cfg := flood.Config{Seed: 1, Symbols: 10, Ticks: 5_000, TSStep: time.Millisecond, Parts: 2}
	s := newServer(cfg, 1, func(result) {})
	server := httptest.NewServer(s.handler())
	defer server.Close()
	waiting := func(n int) func() bool {
		return func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return len(s.waiting) == n
		}
	}

	ctx, leave := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "connected", waiting(1))
	leave()
	_ = resp.Body.Close()
	eventually(t, "left", waiting(0))

	buf := make([]byte, cfg.Ticks*flood.MaxMessage)
	whole := cfg
	whole.Parts = 1
	n, _ := flood.New(whole).Fill(buf)
	want := slices.Sorted(strings.Lines(string(buf[:n])))
	for run := range 2 {
		bodies := make(chan string, 2)
		for range 2 {
			go func() {
				resp, err := http.Get(server.URL + "/stream")
				if err != nil {
					t.Error(err)
					bodies <- ""
					return
				}
				defer func() { _ = resp.Body.Close() }()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Error(err)
				}
				bodies <- string(body)
			}()
		}
		if run == 1 {
			eventually(t, "both wait for the request", waiting(2))
			post(t, server.URL+"/run", nil)
		}
		a, b := <-bodies, <-bodies
		if shared := sharedSymbols(a, b); len(shared) > 0 {
			t.Errorf("run %d: symbols %v are on both connections", run, shared)
		}
		if got := slices.Sorted(strings.Lines(a + b)); !slices.Equal(got, want) {
			t.Errorf("run %d: got %d messages, want the %d of the flood", run, len(got), len(want))
		}
	}
}

func sharedSymbols(a, b string) []string {
	symbols := func(body string) map[string]bool {
		found := map[string]bool{}
		for line := range strings.Lines(body) {
			var m struct{ Symbol string }
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				found[fmt.Sprint(err)] = true
			}
			found[m.Symbol] = true
		}
		return found
	}
	onB := symbols(b)
	return slices.DeleteFunc(slices.Collect(maps.Keys(symbols(a))), func(s string) bool { return !onB[s] })
}
