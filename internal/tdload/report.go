package tdload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"td-alerts/app/platform/sqlite"
)

// Sample is one /metrics read during the run.
type Sample struct {
	T          float64 `json:"t_s"` // since the rule creation started
	RSSMB      float64 `json:"rss_mb"`
	HeapMB     float64 `json:"heap_inuse_mb"`
	Goroutines float64 `json:"goroutines"`
	Ticks      float64 `json:"ticks_total"`
	Credits    float64 `json:"credits_total"`
	Reconnects float64 `json:"reconnects_total"`
	Pending    float64 `json:"pending_symbols"`
	DataAge    float64 `json:"data_age_s"`
	DBMB       float64 `json:"db_mb"`
}

type sampler struct {
	client   *http.Client
	url, db  string
	start    time.Time
	mu       sync.Mutex
	samples  []Sample
	coverage map[string]float64 // largest value of every tdalerts_ series seen
}

func (s *sampler) run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if sc, err := scrape(ctx, s.client, s.url); err == nil {
			s.add(sc, time.Since(s.start), s.db)
		}
	}
}

func (s *sampler) add(sc Scrape, at time.Duration, db string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.coverage == nil {
		s.coverage = map[string]float64{}
	}
	for k, v := range sc {
		if strings.HasPrefix(k, "tdalerts_") {
			if old, ok := s.coverage[k]; !ok || v > old {
				s.coverage[k] = v
			}
		}
	}
	const mb = 1 << 20
	s.samples = append(s.samples, Sample{
		T: at.Seconds(), RSSMB: sc["process_resident_memory_bytes"] / mb, HeapMB: sc["go_memstats_heap_inuse_bytes"] / mb,
		Goroutines: sc["go_goroutines"], Ticks: sc["tdalerts_ticks_total"], Credits: sc["tdalerts_api_credits_total"],
		Reconnects: sc["tdalerts_feed_reconnects_total"], Pending: sc["tdalerts_feed_pending_symbols"],
		DataAge: sc["tdalerts_feed_data_age_seconds"], DBMB: float64(dbSize(db)) / mb,
	})
}

// Report is what a run measured.
type Report struct {
	Config      Config
	Dir         string
	PID         int
	LiveSymbols int
	Pairs       map[string]int // (rule, symbol) pairs per class
	Setup       time.Duration  // creating the rules
	Measured    time.Duration
	DropAt      time.Duration
	Dropped     int
	Samples     []Sample
	Coverage    map[string]float64
	Final       Scrape
	Eval        *evalDriver
	Minutes     []Minute
	Endpoints   map[string]int
	DBBytes     int64

	Alerts  map[string]int // per class: live, eval, daily, news
	Live    Percentiles    // detected_at - triggered_at (arrival) of live stream alerts
	PerMin  map[string]int // live alerts per detected minute, to show their spread
	CPUTop  string
	HeapTop string
	Restart struct {
		Stop, Healthz, Ready time.Duration
		Metrics              Scrape
	}
}

func (r *Report) countPairs(rules []Rule) {
	r.Pairs = map[string]int{}
	for _, x := range rules {
		r.Pairs[x.Class] += x.Pairs
	}
}

type alertJSON struct {
	RuleID      string         `json:"rule_id"`
	Symbol      string         `json:"symbol"`
	TriggeredAt time.Time      `json:"triggered_at"`
	DetectedAt  time.Time      `json:"detected_at"`
	Values      map[string]any `json:"values"`
}

// readAlerts reads every user's alerts and measures the live ones.
func (r *Report) readAlerts(ctx context.Context, c *http.Client, base string, users int, live []string) error {
	isLive := map[string]bool{}
	for _, s := range live {
		isLive[s] = true
	}
	r.Alerts = map[string]int{}
	r.PerMin = map[string]int{}
	var (
		mu   sync.Mutex
		lat  []time.Duration
		errs []error
		wg   sync.WaitGroup
	)
	next := make(chan int)
	for range 8 {
		wg.Go(func() {
			for u := range next {
				var body struct {
					Alerts []alertJSON `json:"alerts"`
				}
				if err := getJSON(ctx, c, fmt.Sprintf("%s/users/u%03d/alerts", base, u), &body); err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					continue
				}
				mu.Lock()
				for _, a := range body.Alerts {
					switch {
					case isLive[a.Symbol]:
						r.Alerts["live"]++
						lat = append(lat, a.DetectedAt.Sub(a.TriggeredAt))
						r.PerMin[a.DetectedAt.Truncate(time.Minute).Format(time.TimeOnly)]++
					case strings.HasPrefix(a.Symbol, "EVAL:"):
						r.Alerts["eval"]++
					case a.Values["news_id"] != nil:
						r.Alerts["news"]++
					default:
						r.Alerts["daily"]++
					}
				}
				mu.Unlock()
			}
		})
	}
	for u := range users {
		next <- u
	}
	close(next)
	wg.Wait()
	if len(errs) > 0 {
		return fmt.Errorf("%d alert reads failed, first: %w", len(errs), errs[0])
	}
	r.Live = Summarise(lat)
	return nil
}

func getJSON(ctx context.Context, c *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// insertBrokenRule stores a rule that no longer compiles, so the restart counts a skipped rule.
func insertBrokenRule(ctx context.Context, path string) error {
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	_, err = db.Write.ExecContext(ctx, `INSERT INTO rules (id, user_id, name, symbols, condition, class, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"tdload-broken", "u000", "broken on purpose", `["BTC/USD"]`, `{"left":{"price":{}},"op":"bogus","right":{"value":1}}`, "stream", time.Now().UnixNano())
	return err
}

// pprofTop is `go tool pprof -top` of a profile, its first entries only.
func pprofTop(path string) string {
	var out bytes.Buffer
	cmd := exec.Command("go", "tool", "pprof", "-top", "-nodecount=5", path)
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		return fmt.Sprintf("pprof %s: %v\n%s", path, err, out.String())
	}
	return out.String()
}

// Text is the report for people.
func (r *Report) Text() string {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	ms := func(d time.Duration) string { return fmt.Sprintf("%.1f ms", float64(d.Microseconds())/1000) }
	m := r.Config.Mix
	p("# tdload report (%s)", r.Dir)
	p("rules %d (stream %d, daily %d, news %d, eval %d) of %d users; pairs %v; live symbols %d; daily symbols %d; EVAL symbols %d",
		m.Total(), m.Stream, m.Daily, m.News, m.Eval, m.Users, r.Pairs, r.LiveSymbols, m.DailySymbols, m.EvalSymbols)
	p("rule creation %s (%.0f rules/s); measured %s after it; server pid %d", r.Setup.Round(time.Millisecond),
		float64(m.Total())/r.Setup.Seconds(), r.Measured.Round(time.Second), r.PID)

	p("\n## Latency")
	p("live alerts, detected_at - triggered_at (arrival): n=%d p50 %s p95 %s p99 %s max %s", r.Live.N, ms(r.Live.P50), ms(r.Live.P95), ms(r.Live.P99), ms(r.Live.Max))
	h := r.Final.Family("tdalerts_alert_latency_seconds")
	if q50, ok := h.HistogramQuantile("tdalerts_alert_latency_seconds", 0.5); ok {
		q95, _ := h.HistogramQuantile("tdalerts_alert_latency_seconds", 0.95)
		q99, _ := h.HistogramQuantile("tdalerts_alert_latency_seconds", 0.99)
		p("metric tdalerts_alert_latency_seconds: n=%.0f p50 %.1f ms p95 %.1f ms p99 %.1f ms", h["tdalerts_alert_latency_seconds_count"], q50*1000, q95*1000, q99*1000)
	} else {
		p("metric tdalerts_alert_latency_seconds: no observations")
	}
	ev := r.Eval
	ev.mu.Lock()
	evLat := Summarise(slices.Clone(ev.latency))
	evTicks, evFail, evErr := ev.ticks, ev.failures, ev.lastErr
	ev.mu.Unlock()
	p("POST /eval/ticks (%d ticks a batch, commit included): n=%d p50 %s p95 %s p99 %s max %s; failures %d %s",
		len(ev.symbols), evLat.N, ms(evLat.P50), ms(evLat.P95), ms(evLat.P99), ms(evLat.Max), evFail, evErr)

	p("\n## Throughput")
	first, last := r.steady()
	if last.T > first.T {
		dt := last.T - first.T
		tps := (last.Ticks - first.Ticks) / dt
		p("live ticks/s %.0f (t=%.0fs..%.0fs); eval ticks/s %.0f", tps, first.T, last.T, float64(evTicks)/r.Measured.Seconds())
		perLive := float64(r.Pairs["stream"]) / float64(max(1, r.LiveSymbols))
		perEval := float64(r.Pairs["eval"]) / float64(max(1, m.EvalSymbols))
		p("rule evaluations/s (ticks x rules on the tick's symbol): live %.0f (%.1f rules a symbol), eval %.0f (%.1f rules a symbol)",
			tps*perLive, perLive, float64(evTicks)/r.Measured.Seconds()*perEval, perEval)
	}
	p("alerts: %v; live alerts per minute: %v", r.Alerts, r.PerMin)

	p("\n## Memory and disk (t from the start of rule creation)")
	for _, s := range r.Samples {
		p("t=%4.0fs rss %6.1f MB heap %6.1f MB goroutines %4.0f ticks %8.0f credits %6.0f reconnects %.0f pending %.0f db %6.1f MB",
			s.T, s.RSSMB, s.HeapMB, s.Goroutines, s.Ticks, s.Credits, s.Reconnects, s.Pending, s.DBMB)
	}
	p("SQLite at the end (file + WAL): %.1f MB", float64(r.DBBytes)/(1<<20))

	p("\n## Credits (budget %d a minute)", r.Config.Credits)
	total429 := 0
	for _, mi := range r.Minutes {
		p("%s calls %d 429s %d", mi.Start.Format(time.TimeOnly), mi.Calls, mi.R429)
		total429 += mi.R429
	}
	p("429 answers: %d; calls per endpoint %v", total429, r.Endpoints)

	p("\n## Feed drop")
	p("dropped %d connection(s) at t=%s after the start of the measured run", r.Dropped, r.DropAt.Round(time.Second))

	p("\n## Metrics (largest value seen, run and restart)")
	keys := make([]string, 0, len(r.Coverage))
	for k := range r.Coverage {
		if !strings.Contains(k, "_bucket{") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		p("%s %g", k, r.Coverage[k])
	}

	p("\n## Restart (SIGTERM, a broken rule inserted, start)")
	p("stop %s; healthz after %s; readyz after %s", r.Restart.Stop.Round(time.Millisecond), r.Restart.Healthz.Round(time.Millisecond), r.Restart.Ready.Round(time.Millisecond))
	p("after the restart: rss %.1f MB, rules skipped %g", r.Restart.Metrics["process_resident_memory_bytes"]/(1<<20), r.Restart.Metrics["tdalerts_rules_skipped_total"])

	p("\n## CPU profile (top 5)\n%s", r.CPUTop)
	p("## Heap profile, in use (top 5)\n%s", r.HeapTop)
	return b.String()
}

// steady returns the samples that bound the measured run: the first after rule creation and the last.
func (r *Report) steady() (Sample, Sample) {
	if len(r.Samples) == 0 {
		return Sample{}, Sample{}
	}
	first := r.Samples[0]
	for _, s := range r.Samples {
		if s.T >= r.Setup.Seconds() {
			first = s
			break
		}
	}
	return first, r.Samples[len(r.Samples)-1]
}
