package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/app/marketdata/client"
	marketdata "td-alerts/app/marketdata/service"
	newsworker "td-alerts/app/news/worker"
	"td-alerts/app/platform/secret"
	"td-alerts/app/platform/sqlite"
	rulesrepo "td-alerts/app/rules/repository"
	rulesservice "td-alerts/app/rules/service"
	"td-alerts/internal/tdstub"
)

// liveNews wires rules (created on the virtual clock), market data over restURL and the news worker
// on dbPath, as serve does, and runs the worker until the returned stop is called.
func liveNews(t *testing.T, dbPath, restURL string, vc *vclock) (*wiring, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.Config{BaseURL: restURL, APIKey: secret.Secret("test"), Timeout: 5 * time.Second}, nil)
	if err != nil {
		t.Fatal(err)
	}
	clock := jumpingClock(vc)
	credits := marketdata.DefaultConfig()
	credits.MaxAttempts = 1
	md, err := marketdata.New(credits, c, marketdata.Options{Clock: &clock, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{}
	cfg.News.Worker = newsworker.Config{Interval: 20 * time.Millisecond, RetryAfter: 20 * time.Millisecond, Concurrency: 2}
	cfg.News.PageSize, cfg.News.MaxPages = 2, 20 // the stub's recorded page size: the AAPL list has two pages
	w := &wiring{cfg: cfg, db: db, marketData: md, logger: slog.New(slog.DiscardHandler)}
	if w.dailyData, err = marketdata.NewDaily(md, marketdata.DefaultDailyConfig()); err != nil {
		t.Fatal(err)
	}
	for _, wire := range []func(*wiring) error{wireStream, wireRules} {
		if err := wire(w); err != nil {
			t.Fatal(err)
		}
	}
	// Rules are created on the virtual clock, which the stub's press releases are dated against.
	w.rules = rulesservice.New(rulesrepo.NewStore(db.Write, db.Read), w.parser, w.stream, w.ruleChanged, vc.Now, rand.Text)
	live := newNewsWorker(w, vc.Now)
	w.onRuleChange = append(w.onRuleChange, live.Wake)
	done := make(chan error, 1)
	go func() { done <- live.Run(ctx) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Errorf("news worker: %v", err)
			}
			_ = db.Close()
		})
	}
	t.Cleanup(stop)
	return w, stop
}

// newsAlerts returns "rule news_id triggered_at" for every stored alert, sorted.
func newsAlerts(t *testing.T, w *wiring) []string {
	t.Helper()
	rows, err := w.db.Read.Query(`SELECT rule_id, "values", triggered_at FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var rule, values string
		var at int64
		if err := rows.Scan(&rule, &values, &at); err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(values), &v); err != nil {
			t.Fatal(err)
		}
		id, _ := v["news_id"].(string)
		if title, _ := v["title"].(string); title == "" {
			t.Errorf("alert of rule %s on %s has no title: %s", rule, id, values)
		}
		out = append(out, rule+" "+id+" "+time.Unix(0, at).UTC().Format(time.RFC3339))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func baselineTaken(t *testing.T, w *wiring, rule, symbol string) bool {
	t.Helper()
	var n int
	if err := w.db.Read.QueryRow(`SELECT count(*) FROM news WHERE rule_id = ? AND symbol = ? AND id = ''`, rule, symbol).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// pageFaults fails the next press release requests for a given page, once per arming.
type pageFaults struct {
	next http.Handler
	mu   sync.Mutex
	fail map[string]int // page -> failures left
	seen map[string]int // page -> requests served
}

func (p *pageFaults) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/press_releases") {
		page := r.URL.Query().Get("page")
		p.mu.Lock()
		p.seen[page]++
		fail := p.fail[page] > 0
		if fail {
			p.fail[page]--
		}
		p.mu.Unlock()
		if fail {
			http.Error(w, `{"code":503,"message":"injected","status":"error"}`, http.StatusServiceUnavailable)
			return
		}
	}
	p.next.ServeHTTP(w, r)
}

func (p *pageFaults) arm(page string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fail[page]++
}

func (p *pageFaults) served(page string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen[page]
}

func inject(t *testing.T, url, symbol, title string, at time.Time) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"press_release": map[string]string{
		"symbol": symbol, "title": title, "datetime": at.Format(time.RFC3339),
	}})
	resp, err := http.Post(url+"/_stub/fault", "application/json", strings.NewReader(string(body)))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("injecting a press release: %v %v", resp, err)
	}
	_ = resp.Body.Close()
}

// injectedID is the id the stub gives its n-th injected release dated at.
func injectedID(at time.Time, n int) string { return at.Format("20060102") + "ST" + strconv.Itoa(n) }

// settled waits for a few polls of every rule's symbols and returns the alerts then.
func settled(t *testing.T, w *wiring, faults *pageFaults) []string {
	t.Helper()
	before := faults.served("1")
	waitFor(t, "a few more polls", 5*time.Second, func() bool { return faults.served("1") >= before+6 })
	return newsAlerts(t, w)
}

// The acceptance of news rules on the stub, with restarts.
func TestNewsRulesOnTheStub(t *testing.T) {
	sm := samples(t)
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC) // after the recording
	vc := newVClock(t0)
	stub, err := tdstub.New(tdstub.Config{Samples: sm, Now: vc.Now, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	faults := &pageFaults{next: stub.Handler(), fail: map[string]int{}, seen: map[string]int{}}
	srv := httptest.NewServer(faults)
	t.Cleanup(srv.Close)
	dbPath := filepath.Join(t.TempDir(), "db")
	ctx := context.Background()
	at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }

	// An item published two hours before the rules are created: it is in their baseline.
	pre := t0.Add(-2 * time.Hour)
	inject(t, srv.URL, "AAPL", "before creation", pre)
	preID := injectedID(pre, 1)

	w, stop := liveNews(t, dbPath, srv.URL, vc)
	create := func(user, symbol, cond string) string {
		t.Helper()
		id, err := w.rules.Create(ctx, user, user, []string{symbol}, json.RawMessage(cond))
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	plain := create("plain", "AAPL", `{"news":{}}`)
	anyRule := create("any", "AAPL", `{"any":[{"news":{}},{"left":{"price":{}},"op":"gt","right":{"value":500}}]}`)
	// 1000 hours reach back to 2026-10-31: all four recorded AAPL releases, on two pages.
	wide := create("wide", "AAPL", `{"news":{"max_age_hours":1000}}`)
	// The MSFT recording holds one release in seven non-English versions and three English releases.
	msft := create("msft", "MSFT", `{"news":{"max_age_hours":1000}}`)
	btc := create("btc", "BTC/USD", `{"news":{}}`) // the first answer is empty
	for _, r := range []struct{ id, sym string }{{plain, "AAPL"}, {anyRule, "AAPL"}, {wide, "AAPL"}, {msft, "MSFT"}, {btc, "BTC/USD"}} {
		waitFor(t, "the baseline of "+r.id, 5*time.Second, func() bool { return baselineTaken(t, w, r.id, r.sym) })
	}
	want := []string{
		wide + " " + preID + " " + pre.Format(time.RFC3339),
		wide + " 20261203FL11710 2026-12-03T14:57:00Z",
		wide + " 20261111LN94956 2026-11-11T13:37:00Z",
		wide + " 20261109LN92712 2026-11-09T16:46:00Z", // second page
		wide + " 20261102LN86530 2026-11-02T12:30:00Z", // third page
		msft + " 20261208EN14596 2026-12-08T13:30:00Z",
		msft + " 20261203FL11710 2026-12-03T14:57:00Z",
		msft + " 20261202NY10969 2026-12-02T22:37:00Z",
	}
	slices.Sort(want)
	if got := settled(t, w, faults); !slices.Equal(got, want) {
		t.Fatalf("alerts after the baselines\n got %v\nwant %v", got, want)
	}

	// One news item: one alert per rule (AAPL's price is far below 500, so the any-rule fires too).
	vc.Set(t0.Add(time.Minute))
	inject(t, srv.URL, "AAPL", "one", t0.Add(time.Minute))
	one := injectedID(t0.Add(time.Minute), 2)
	for _, r := range []string{plain, anyRule, wide} {
		want = append(want, r+" "+one+" "+at(time.Minute))
	}
	// Two in a row: two alerts per rule.
	inject(t, srv.URL, "AAPL", "two", t0.Add(2*time.Minute))
	inject(t, srv.URL, "AAPL", "three", t0.Add(3*time.Minute))
	for i, d := range []time.Duration{2 * time.Minute, 3 * time.Minute} {
		for _, r := range []string{plain, anyRule, wide} {
			want = append(want, r+" "+injectedID(t0.Add(d), 3+i)+" "+at(d))
		}
	}
	// A late-published item: a new id dated before creation, not in the baseline, fires.
	inject(t, srv.URL, "AAPL", "late", t0.Add(-time.Hour))
	for _, r := range []string{plain, anyRule, wide} {
		want = append(want, r+" "+injectedID(t0.Add(-time.Hour), 5)+" "+at(-time.Hour))
	}
	slices.Sort(want)
	waitFor(t, "the new items' alerts", 5*time.Second, func() bool { return len(newsAlerts(t, w)) == len(want) })
	if got := settled(t, w, faults); !slices.Equal(got, want) {
		t.Fatalf("alerts after new items\n got %v\nwant %v", got, want)
	}
	stop()

	// Restart with a new item whose list fails on its second page first: nothing is lost or repeated.
	faults.arm("2")
	inject(t, srv.URL, "AAPL", "after restart", t0.Add(4*time.Minute))
	inject(t, srv.URL, "BTC/USD", "first btc", t0.Add(4*time.Minute))
	for _, r := range []string{plain, anyRule, wide} {
		want = append(want, r+" "+injectedID(t0.Add(4*time.Minute), 6)+" "+at(4*time.Minute))
	}
	want = append(want, btc+" "+injectedID(t0.Add(4*time.Minute), 7)+" "+at(4*time.Minute))
	slices.Sort(want)
	w, stop = liveNews(t, dbPath, srv.URL, vc)
	waitFor(t, "the alerts after the restart", 5*time.Second, func() bool { return len(newsAlerts(t, w)) >= len(want) })
	if got := settled(t, w, faults); !slices.Equal(got, want) {
		t.Fatalf("alerts after a restart with a failed page\n got %v\nwant %v", got, want)
	}
	faults.mu.Lock()
	left := faults.fail["2"]
	faults.mu.Unlock()
	if left != 0 {
		t.Error("no request for a second page failed")
	}
	stop()

	// Another restart: nothing new, nothing repeated.
	w, _ = liveNews(t, dbPath, srv.URL, vc)
	if got := settled(t, w, faults); !slices.Equal(got, want) {
		t.Errorf("alerts after a second restart\n got %v\nwant %v", got, want)
	}
}

func TestNewsConfig(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{}))
	if err != nil {
		t.Fatal(err)
	}
	if n := cfg.News; n.Worker != newsworker.DefaultConfig() || n.PageSize != 50 || n.MaxPages != 20 {
		t.Errorf("news defaults: %+v", n)
	}
	cfg, err = loadConfig(withKey(map[string]string{"NEWS_POLL_INTERVAL": "30s", "NEWS_PAGE_SIZE": "10"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.News.Worker.Interval != 30*time.Second || cfg.News.PageSize != 10 {
		t.Errorf("news overrides: %+v", cfg.News)
	}
	_, err = loadConfig(withKey(map[string]string{"NEWS_CONCURRENCY": "0", "NEWS_PAGE_SIZE": "0", "NEWS_MAX_PAGES": "0"}))
	for _, name := range []string{"NEWS_CONCURRENCY", "NEWS_PAGE_SIZE", "NEWS_MAX_PAGES"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("error %v does not name %s", err, name)
		}
	}
}
