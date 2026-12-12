// Package tdload is the load test of td-alerts against the local Twelve Data stub (docs/load.md). It
// starts the stub in process, the real server as a child process (with pprof), creates the rule set
// through the API, streams live ticks and EVAL: ticks for a set time, forces a feed drop, then reads
// /metrics, the alerts and the profiles, restarts the server once and writes a report.
package tdload

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"td-alerts/internal/tdstub"
)

// Config is the scenario and where it runs.
type Config struct {
	Duration    time.Duration
	Addr        string // td-alerts
	StubAddr    string
	PprofAddr   string
	OutDir      string // a run directory is made inside
	Samples     string
	Credits     int // the configured budget and the stub's limit
	Live        int // live symbols
	Mix         Mix
	EvalEvery   time.Duration
	EvalStep    time.Duration
	SampleEvery time.Duration
	CPUProfile  time.Duration
}

// Main parses the command line and runs the load test; `tdload serve` is the profiled server.
func Main(args []string) int {
	if len(args) > 0 && args[0] == "serve" {
		return Serve()
	}
	cfg := Config{Mix: DefaultMix()}
	fs := flag.NewFlagSet("tdload", flag.ContinueOnError)
	samples := os.Getenv("TDALERTS_SAMPLES")
	if samples == "" {
		samples = tdstub.DefaultSamplesDir
	}
	fs.DurationVar(&cfg.Duration, "duration", 10*time.Minute, "measured run after the rules are created")
	fs.StringVar(&cfg.Addr, "addr", "127.0.0.1:18720", "td-alerts listen address")
	fs.StringVar(&cfg.StubAddr, "stub-addr", "127.0.0.1:18721", "stub listen address")
	fs.StringVar(&cfg.PprofAddr, "pprof-addr", "127.0.0.1:18722", "pprof listen address of the server")
	fs.StringVar(&cfg.OutDir, "out", "var/load", "directory for the run's files (DB, logs, profiles, report)")
	fs.StringVar(&cfg.Samples, "data", samples, "recorded Twelve Data samples")
	fs.IntVar(&cfg.Credits, "credits", 610, "credits per minute: TWELVEDATA_CREDITS_PER_MINUTE and the stub's limit")
	fs.IntVar(&cfg.Live, "live", 500, "live symbols streamed")
	fs.IntVar(&cfg.Mix.Users, "users", cfg.Mix.Users, "users")
	fs.IntVar(&cfg.Mix.Stream, "stream", cfg.Mix.Stream, "stream rules on live symbols")
	fs.IntVar(&cfg.Mix.Levels, "levels", cfg.Mix.Levels, "of the stream rules, price-level rules (one symbol each)")
	fs.IntVar(&cfg.Mix.Daily, "daily", cfg.Mix.Daily, "daily rules (indicators, fields), two symbols each")
	fs.IntVar(&cfg.Mix.News, "news", cfg.Mix.News, "news rules")
	fs.IntVar(&cfg.Mix.Eval, "eval", cfg.Mix.Eval, "stream rules on EVAL: symbols")
	fs.IntVar(&cfg.Mix.DailySymbols, "daily-symbols", cfg.Mix.DailySymbols, "daily symbols")
	fs.IntVar(&cfg.Mix.EvalSymbols, "eval-symbols", cfg.Mix.EvalSymbols, "EVAL: symbols, one tick each per batch")
	fs.DurationVar(&cfg.EvalEvery, "eval-every", 200*time.Millisecond, "time between /eval/ticks batches")
	fs.DurationVar(&cfg.EvalStep, "eval-step", 5*time.Second, "event time per /eval/ticks batch")
	fs.DurationVar(&cfg.SampleEvery, "sample-every", 10*time.Second, "time between /metrics samples")
	fs.DurationVar(&cfg.CPUProfile, "cpu-profile", 30*time.Second, "length of the CPU profile")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := Run(ctx, cfg, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "tdload:", err)
		return 1
	}
	return 0
}

// Run runs the scenario and writes the report to out and to the run directory.
func Run(ctx context.Context, cfg Config, out io.Writer) error {
	dir := filepath.Join(cfg.OutDir, time.Now().UTC().Format("20060102T150405Z"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	logf := func(format string, a ...any) {
		_, _ = fmt.Fprintf(out, "%s "+format+"\n", append([]any{time.Now().Format(time.TimeOnly)}, a...)...)
	}
	stub, err := StartStub(cfg.Samples, cfg.StubAddr, cfg.Credits, cfg.Live)
	if err != nil {
		return fmt.Errorf("stub: %w", err)
	}
	defer func() { _ = stub.Close(context.Background()) }()
	logf("stub on %s, %d live symbols", stub.URL, len(stub.Live))

	dbPath := filepath.Join(dir, "td-alerts.db")
	env := []string{
		"HTTP_ADDR=" + cfg.Addr, "DB_PATH=" + dbPath, "LOG_LEVEL=info",
		"TWELVEDATA_REST_URL=" + stub.URL, "TWELVEDATA_WS_URL=" + stub.WSURL, "TWELVEDATA_API_KEY=load",
		fmt.Sprintf("TWELVEDATA_CREDITS_PER_MINUTE=%d", cfg.Credits),
		fmt.Sprintf("TWELVEDATA_WS_MAX_SYMBOLS=%d", cfg.Live),
		PprofAddrEnv + "=" + cfg.PprofAddr,
	}
	base := "http://" + cfg.Addr
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{MaxIdleConnsPerHost: 64}}
	srv, err := startServer(env, filepath.Join(dir, "server.log"))
	if err != nil {
		return err
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = srv.stop(30 * time.Second)
		}
	}()
	if _, err := waitHTTP(ctx, client, base+"/healthz", srv); err != nil {
		return err
	}
	logf("td-alerts pid %d on %s, db %s", srv.PID(), base, dbPath)

	rep := &Report{Config: cfg, Dir: dir, PID: srv.PID(), LiveSymbols: len(stub.Live)}
	prices, err := probePrices(ctx, stub.WSURL, stub.Live, 5*time.Second)
	if err != nil {
		return fmt.Errorf("price probe: %w", err)
	}
	logf("prices of %d live symbols probed", len(prices))
	rules := Rules(cfg.Mix, stub.Live, prices)
	rep.countPairs(rules)
	t0 := time.Now()
	sampler := &sampler{client: client, url: base + "/metrics", db: dbPath, start: t0}
	sctx, stopSampling := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { sampler.run(sctx, cfg.SampleEvery) })

	if err := createRules(ctx, client, base, rules); err != nil {
		stopSampling()
		return err
	}
	rep.Setup = time.Since(t0)
	logf("%d rules created in %s", len(rules), rep.Setup.Round(time.Millisecond))

	ev := &evalDriver{client: client, url: base + "/eval/ticks", every: cfg.EvalEvery, step: cfg.EvalStep}
	for i := range cfg.Mix.EvalSymbols {
		ev.symbols = append(ev.symbols, EvalSymbol(i))
	}
	ectx, stopEval := context.WithCancel(ctx)
	wg.Go(func() { ev.run(ectx) })
	measured := time.Now()

	events := []struct {
		at   time.Duration
		name string
		do   func() error
	}{
		{cfg.Duration * 3 / 10, "inject a press release for AAPL (every daily symbol)", func() error {
			return postJSON(ctx, client, stub.URL+"/_stub/fault", `{"press_release":{"symbol":"AAPL","title":"tdload release"}}`)
		}},
		{cfg.Duration / 2, "drop the WebSocket", func() error {
			rep.DropAt = time.Since(measured)
			rep.Dropped = stub.DropAll()
			return nil
		}},
		{cfg.Duration * 6 / 10, "CPU profile", func() error {
			return fetch(ctx, client, fmt.Sprintf("http://%s/debug/pprof/profile?seconds=%d", cfg.PprofAddr, int(cfg.CPUProfile.Seconds())),
				filepath.Join(dir, "cpu.pprof"))
		}},
	}
	for _, e := range events {
		if err := sleepUntil(ctx, measured.Add(e.at)); err != nil {
			break
		}
		logf("%s", e.name)
		if err := e.do(); err != nil {
			logf("%s: %v", e.name, err)
		}
	}
	if err := sleepUntil(ctx, measured.Add(cfg.Duration)); err != nil {
		stopEval()
		stopSampling()
		wg.Wait()
		return err
	}
	rep.Measured = time.Since(measured)
	if err := fetch(ctx, client, "http://"+cfg.PprofAddr+"/debug/pprof/heap", filepath.Join(dir, "heap.pprof")); err != nil {
		logf("heap profile: %v", err)
	}
	stopEval()
	stopSampling()
	wg.Wait()
	final, err := scrape(ctx, client, base+"/metrics")
	if err != nil {
		return err
	}
	sampler.add(final, time.Since(t0), dbPath)
	rep.Samples = sampler.samples
	rep.Coverage = sampler.coverage
	rep.Final = final
	rep.Eval = ev
	rep.Minutes, rep.Endpoints = stub.Minutes()
	logf("reading alerts of %d users", cfg.Mix.Users)
	if err := rep.readAlerts(ctx, client, base, cfg.Mix.Users, stub.Live); err != nil {
		return err
	}
	rep.DBBytes = dbSize(dbPath)

	logf("restart: SIGTERM to pid %d", srv.PID())
	stopAt := time.Now()
	if err := srv.stop(30 * time.Second); err != nil {
		logf("stop: %v", err)
	}
	stopped = true
	rep.Restart.Stop = time.Since(stopAt)
	if err := insertBrokenRule(ctx, dbPath); err != nil {
		logf("broken rule: %v", err)
	}
	srv, err = startServer(env, filepath.Join(dir, "server.log"))
	if err != nil {
		return err
	}
	stopped = false
	if rep.Restart.Healthz, err = waitHTTP(ctx, client, base+"/healthz", srv); err != nil {
		return err
	}
	if rep.Restart.Ready, err = waitHTTP(ctx, client, base+"/readyz", srv); err != nil {
		return err
	}
	if after, err := scrape(ctx, client, base+"/metrics"); err == nil {
		rep.Restart.Metrics = after
		for k, v := range after {
			if strings.HasPrefix(k, "tdalerts_") && v > rep.Coverage[k] {
				rep.Coverage[k] = v
			}
		}
	}
	logf("restart: healthz after %s, readyz after %s", rep.Restart.Healthz.Round(time.Millisecond), rep.Restart.Ready.Round(time.Millisecond))
	err = srv.stop(30 * time.Second)
	stopped = true
	if err != nil {
		logf("stop: %v", err)
	}

	rep.CPUTop = pprofTop(filepath.Join(dir, "cpu.pprof"))
	rep.HeapTop = pprofTop(filepath.Join(dir, "heap.pprof"))
	text := rep.Text()
	_, _ = fmt.Fprint(out, text)
	if err := os.WriteFile(filepath.Join(dir, "report.txt"), []byte(text), 0o644); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(struct {
		Samples []Sample
		Minutes []Minute
	}{rep.Samples, rep.Minutes}, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "series.json"), raw, 0o644)
}

func sleepUntil(ctx context.Context, t time.Time) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Until(t)):
		return nil
	}
}

// createRules posts every rule with a few workers; any answer but 201 stops the run.
func createRules(ctx context.Context, c *http.Client, base string, rules []Rule) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan Rule)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for r := range next {
				if err := post(ctx, c, base+"/users/"+r.User+"/rules", r.Body, http.StatusCreated); err != nil {
					cancel(fmt.Errorf("rule %s: %w", r.Body, err))
					return
				}
			}
		})
	}
	for _, r := range rules {
		select {
		case next <- r:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(next)
	wg.Wait()
	if err := context.Cause(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return ctx.Err()
}

func post(ctx context.Context, c *http.Client, url string, body []byte, want int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		return fmt.Errorf("POST %s: %s: %s", url, resp.Status, b)
	}
	return nil
}

func postJSON(ctx context.Context, c *http.Client, url, body string) error {
	return post(ctx, c, url, []byte(body), http.StatusOK)
}

// fetch saves the body of a GET to path.
func fetch(ctx context.Context, c *http.Client, url, path string) error {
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
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func scrape(ctx context.Context, c *http.Client, url string) (Scrape, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	return ParseMetrics(resp.Body)
}

// dbSize is the SQLite file plus its WAL.
func dbSize(path string) int64 {
	var n int64
	for _, p := range []string{path, path + "-wal"} {
		if st, err := os.Stat(p); err == nil {
			n += st.Size()
		}
	}
	return n
}
