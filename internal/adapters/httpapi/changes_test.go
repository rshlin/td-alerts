package httpapi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/scan"
	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/adapters/render"
	"td-alerts/internal/adapters/rulestore"
	"td-alerts/internal/app"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

const aboveRule = `{"owner":"u1","symbol":"AAPL","series":{"kind":"last"},"mode":"is_above","level":100,"rearm":"every"}`

// client calls a handler without a network, so that it works in a synctest bubble.
type client struct {
	t *testing.T
	http.Handler
}

func (c client) do(method, target, key, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(c.t.Context(), method, target, strings.NewReader(body))
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	c.ServeHTTP(w, r)
	return w
}

// expect checks the status, and that a client is told when to try again.
func (c client) expect(status int, method, target, key, body string) *httptest.ResponseRecorder {
	c.t.Helper()
	w := c.do(method, target, key, body)
	if w.Code != status || (status == http.StatusServiceUnavailable) != (w.Header().Get("Retry-After") == "1") {
		c.t.Fatalf("%s %s: %d %v %s, want %d", method, target, w.Code, w.Header(), w.Body, status)
	}
	return w
}

// heldJournal does not append before release is closed.
type heldJournal struct {
	*firelog.Log
	release chan struct{}
}

func (h heldJournal) Append(b *domain.FiringBatch, emitNS int64) {
	<-h.release
	h.Log.Append(b, emitNS)
}

// system is the API with a real engine and store.
type system struct {
	client
	engine  *app.Engine
	store   *rulestore.Store
	journal heldJournal
	open    func() // lets the journal go on
	n       int    // ticks sent
}

func newSystem(t *testing.T) *system {
	t.Helper()
	s := &system{store: openStore(t), journal: heldJournal{firelog.New(firelog.Config{}), make(chan struct{})}}
	s.open = sync.OnceFunc(func() { close(s.journal.release) })
	s.engine = app.NewEngine(app.Settings{
		Shards: 2, BatchTicks: 256, FiringCap: 1, ReadBuffer: 64 << 10, MaxSymbols: 1000, MaxPending: 1024,
	}, app.Deps{
		Journal: s.journal, Store: s.store, Renderer: render.New(),
		NewDecoder: func() ports.Decoder { return scan.New(decoder.Options{}) },
	})
	s.client = client{t, New(Deps{
		Rules: s.engine, Store: s.store, Journal: s.journal, RecordLatency: s.engine.RecordLatency, TSResolution: 1_000_000_000,
	})}
	return s
}

func (s *system) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.engine.Run(ctx) }()
	s.t.Cleanup(func() {
		s.open()
		cancel()
		if err := <-done; err != nil {
			s.t.Error(err)
		}
	})
}

// release lets the journal go on and waits until the synctest bubble is idle.
func (s *system) release() {
	s.open()
	synctest.Wait()
}

// feed sends ticks of AAPL.
func (s *system) feed(prices ...float64) {
	s.t.Helper()
	var lines strings.Builder
	for _, p := range prices {
		s.n++
		fmt.Fprintf(&lines, `{"event":"price","symbol":"AAPL","timestamp":%d,"price":%g}`+"\n", 1592249566+s.n, p)
	}
	conn := struct {
		io.Reader
		io.Writer
	}{strings.NewReader(lines.String()), io.Discard}
	if err := s.engine.Ingest(s.t.Context(), conn, framing.NDJSON()); err != nil {
		s.t.Fatal(err)
	}
}

// block makes the shard of AAPL wait for the journal, with a rule of its own and a last
// price of 101.
func (s *system) block() {
	s.t.Helper()
	s.expect(http.StatusOK, http.MethodPost, "/rules", "", strings.NewReplacer("u1", "blocker", "is_above", "crosses").Replace(aboveRule))
	s.feed(slices.Repeat([]float64{99, 101}, 20)...)
}

func (s *system) stored(owner string) []*domain.Rule {
	s.t.Helper()
	rules, err := s.store.List(s.t.Context(), owner)
	if err != nil {
		s.t.Fatal(err)
	}
	return rules
}

func TestRuleBeforeFirstConnectFiresExactlyOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSystem(t)
		s.run()
		s.release()
		s.feed(101)
		s.expect(http.StatusOK, http.MethodPost, "/rules", "", aboveRule)
		s.feed(102)
		var got strings.Builder
		for range 2 { // connections
			ctx, cancel := context.WithCancel(t.Context())
			w := httptest.NewRecorder()
			go s.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/alerts/stream?owner=u1", http.NoBody))
			synctest.Wait()
			cancel()
			synctest.Wait()
			got.WriteString(w.Body.String())
		}
		if strings.Count(got.String(), "data: ") != 1 {
			t.Errorf("got %q, want one firing", got.String())
		}
	})
}

func TestRetryAfterTimeoutCreatesOneRule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSystem(t)
		s.run()
		s.block()
		for range 2 {
			s.expect(http.StatusServiceUnavailable, http.MethodPost, "/rules", "k", aboveRule)
		}
		s.release()
		first := s.expect(http.StatusOK, http.MethodPost, "/rules", "k", aboveRule).Body.String()
		again := s.expect(http.StatusOK, http.MethodPost, "/rules", "k", aboveRule).Body.String()
		rules := s.stored("u1")
		if again != first || len(rules) != 1 || !strings.Contains(first, rules[0].ID) {
			t.Errorf("replies %s and %s, %d rules stored", first, again, len(rules))
		}
		if slots := s.engine.Stats().Slots; slots != 2 {
			t.Errorf("%d rules live, want the blocker and one more", slots)
		}
	})
}

func TestSameKeyDifferentBodyConflicts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSystem(t)
		s.run()
		s.block()
		other := strings.Replace(aboveRule, "100", "200", 1)
		s.expect(http.StatusServiceUnavailable, http.MethodPost, "/rules", "k", aboveRule)
		s.expect(http.StatusConflict, http.MethodPost, "/rules", "k", other)
		s.release()
		s.expect(http.StatusConflict, http.MethodPost, "/rules", "k", other)
		s.expect(http.StatusOK, http.MethodPost, "/rules", "k", strings.Replace(aboveRule, "u1", "u2", 1))
		if len(s.stored("u1")) != 1 || len(s.stored("u2")) != 1 {
			t.Error("want one rule of each owner")
		}
	})
}

func TestDeleteIsNotConfirmedWhileTheRuleMayFire(t *testing.T) {
	for _, pending := range []bool{false, true} { // whether the add is, too
		synctest.Test(t, func(t *testing.T) {
			s := newSystem(t)
			s.run()
			if pending {
				s.block()
				s.expect(http.StatusServiceUnavailable, http.MethodPost, "/rules", "", aboveRule)
			} else {
				s.expect(http.StatusOK, http.MethodPost, "/rules", "", aboveRule)
				s.block()
			}
			path := "/rules/" + s.stored("u1")[0].ID + "?owner="
			s.expect(http.StatusNotFound, http.MethodDelete, path+"u2", "", "")
			for range 2 {
				s.expect(http.StatusServiceUnavailable, http.MethodDelete, path+"u1", "", "")
			}
			s.release()
			s.expect(http.StatusNotFound, http.MethodDelete, path+"u1", "", "")
			if slots, stored := s.engine.Stats().Slots, len(s.stored("u1")); slots != 1 || stored != 0 {
				t.Errorf("%d rules live, want only the blocker; %d stored", slots, stored)
			}
		})
	}
}

// If the rule were stored at once, the engine would load it and then add it again.
func TestRuleIsNotStoredBeforeTheEngineIsReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSystem(t)
		s.expect(http.StatusServiceUnavailable, http.MethodPost, "/rules", "k", aboveRule)
		if n := len(s.stored("")); n != 0 {
			t.Errorf("%d rules stored", n)
		}
		s.run()
		s.expect(http.StatusOK, http.MethodPost, "/rules", "k", aboveRule)
	})
}

func TestRulesTheEngineRefusesAreNotStored(t *testing.T) {
	for _, c := range []struct {
		name   string
		err    error
		late   bool // after the client was told to retry
		status int
	}{
		{"refused", errors.New("refused"), false, http.StatusInternalServerError},
		{"unavailable", ports.ErrUnavailable, false, http.StatusServiceUnavailable},
		{"refused late", errors.New("refused"), true, http.StatusServiceUnavailable},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				refuse := make(chan struct{})
				engine := &fakeEngine{fail: c.err, before: func([]*domain.Rule) { <-refuse }}
				if !c.late {
					close(refuse)
				}
				store := openStore(t)
				api := client{t, New(Deps{Rules: engine, Store: store, TSResolution: 1})}
				api.expect(c.status, http.MethodPost, "/rules", "k", aboveRule)
				if c.late {
					close(refuse)
					synctest.Wait()
				}
				if rules, err := store.List(t.Context(), ""); err != nil || len(rules) != 0 {
					t.Errorf("stored: %v, %v", rules, err)
				}
				engine.fail = nil
				api.expect(http.StatusOK, http.MethodPost, "/rules", "k", aboveRule)
			})
		})
	}
}

func TestDeleteBetweenStoreAndEngineLosesNothing(t *testing.T) {
	engine := &fakeEngine{}
	api := client{t, New(Deps{Rules: engine, Store: openStore(t), TSResolution: 1})}
	var path string
	engine.before = func(rules []*domain.Rule) {
		path = "/rules/" + rules[0].ID + "?owner=u1"
		api.expect(http.StatusServiceUnavailable, http.MethodDelete, path, "", "")
	}
	api.expect(http.StatusOK, http.MethodPost, "/rules", "", aboveRule)
	api.expect(http.StatusOK, http.MethodDelete, path, "", "")
}

// brokenStore fails to delete as long as broken is set.
type brokenStore struct {
	*rulestore.Store
	broken bool
}

func (s *brokenStore) Delete(ctx context.Context, owner, id string) error {
	if s.broken {
		return errors.New("disk full")
	}
	return s.Store.Delete(ctx, owner, id)
}

func TestFailedCleanupIsReportedOnce(t *testing.T) {
	engine := &fakeEngine{fail: errors.New("refused")}
	api := client{t, New(Deps{Rules: engine, Store: &brokenStore{openStore(t), true}, TSResolution: 1})}
	body := api.expect(http.StatusInternalServerError, http.MethodPost, "/rules", "",
		"["+aboveRule+","+aboveRule+","+aboveRule+"]").Body.String()
	if strings.Count(body, "disk full") != 1 || !strings.Contains(body, "3 of 3") || !strings.Contains(body, "refused") {
		t.Error(body)
	}
}

func TestDeleteCanBeRepeatedAfterAStoreFailure(t *testing.T) {
	engine, store := &fakeEngine{}, &brokenStore{openStore(t), true}
	api := client{t, New(Deps{Rules: engine, Store: store, TSResolution: 1})}
	api.expect(http.StatusOK, http.MethodPost, "/rules", "", aboveRule)
	path := "/rules/" + engine.live[0].ID + "?owner=u1"
	api.expect(http.StatusInternalServerError, http.MethodDelete, path, "", "")
	store.broken = false
	api.expect(http.StatusOK, http.MethodDelete, path, "", "")
	api.expect(http.StatusNotFound, http.MethodDelete, path, "", "")
}

// More clients at once than changes may be unfinished. Fake time would hide waits for a
// lock of the database.
func TestBurstOfRulesIsStoredAndLive(t *testing.T) {
	s := newSystem(t)
	s.run()
	s.open()
	statuses := make([]int, 3000)
	var clients sync.WaitGroup
	for i := range statuses {
		clients.Go(func() { statuses[i] = s.do(http.MethodPost, "/rules", "", aboveRule).Code })
	}
	clients.Wait()
	want := len(statuses)
	if failed := slices.DeleteFunc(statuses, func(status int) bool { return status == http.StatusOK }); len(failed) != 0 {
		t.Errorf("%d clients failed, the first with %d", len(failed), failed[0])
	}
	if stored, live := len(s.stored("")), s.engine.Stats().Slots; stored != want || live != want {
		t.Errorf("%d rules stored, %d live, want %d", stored, live, want)
	}
}

// heldStore keeps Put or Delete, whichever held names, waiting until release is closed.
type heldStore struct {
	*rulestore.Store
	held    string
	release chan struct{}
	puts    atomic.Int32
}

func (s *heldStore) Put(ctx context.Context, rules []*domain.Rule) error {
	s.puts.Add(1)
	if s.held == "put" {
		<-s.release
	}
	return s.Store.Put(ctx, rules)
}

func (s *heldStore) Delete(ctx context.Context, owner, id string) error {
	if s.held == "delete" {
		<-s.release
	}
	return s.Store.Delete(ctx, owner, id)
}

func TestChangeIsPendingUntilTheStoreIsDone(t *testing.T) {
	for _, c := range []struct {
		name, held string
		refused    bool // by the engine, so that held is the cleanup
		deletion   bool
	}{
		{"store write", "put", false, false},
		{"cleanup", "delete", true, false},
		{"deletion", "delete", false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				engine := &fakeEngine{}
				store := &heldStore{Store: openStore(t), release: make(chan struct{})}
				h := New(Deps{Rules: engine, Store: store, TSResolution: 1, MaxPending: 1})
				api := client{t, h}
				method, path := http.MethodPost, "/rules"
				if c.deletion {
					api.expect(http.StatusOK, method, path, "", aboveRule)
					method, path = http.MethodDelete, "/rules/"+engine.live[0].ID+"?owner=u1"
				}
				if c.refused {
					engine.fail = errors.New("refused")
				}
				store.held = c.held
				api.expect(http.StatusServiceUnavailable, method, path, "", aboveRule)

				puts := store.puts.Load()
				api.expect(http.StatusServiceUnavailable, http.MethodPost, "/rules", "", aboveRule)
				if store.puts.Load() != puts {
					t.Error("a change above the limit reached the store")
				}
				drained := make(chan error, 1)
				go func() { drained <- h.Drain(t.Context()) }()
				synctest.Wait()
				if len(drained) != 0 {
					t.Error("Drain did not wait for the store")
				}
				close(store.release)
				if err := <-drained; err != nil {
					t.Error(err)
				}
			})
		})
	}
}

func TestHalfClosedConnectionGetsNoFalseConfirmation(t *testing.T) {
	blocked := make(chan struct{})
	engine := &fakeEngine{before: func([]*domain.Rule) { <-blocked }}
	url := serve(t, Deps{Rules: engine, Store: openStore(t), TSResolution: 1})
	defer close(blocked)
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "POST /rules HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n%s", len(aboveRule), aboveRule); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" {
		t.Errorf("%s %v, want 503", resp.Status, resp.Header)
	}
}

func TestOldKeysAreForgottenButNotPendingOnes(t *testing.T) {
	keys := newKeyedChanges(2, 10)
	var runs []string
	do := func(key string, wait <-chan struct{}) *change {
		started := make(chan struct{})
		c, _ := keys.do(sha256.Sum256([]byte(key)), digest{}, func() (reply, bool) {
			runs = append(runs, key)
			close(started)
			<-wait
			size := 1
			if key == "big" {
				size = 11 // above the limit: kept only as long as it is the newest
			}
			return reply{body: make([]byte, size)}, true
		})
		select {
		case <-started:
		case <-c.done:
		}
		return c
	}
	now, later := make(chan struct{}), make(chan struct{})
	close(now)
	pending := do("pending", later)
	for _, key := range []string{"a", "b", "c", "b", "c", "a", "big", "big", "a", "big"} {
		<-do(key, now).done
	}
	if again, _ := keys.do(sha256.Sum256([]byte("pending")), digest{}, nil); again != pending {
		t.Error("an unfinished change was forgotten")
	}
	close(later)
	<-pending.done
	if want := []string{"pending", "a", "b", "c", "a", "big", "a", "big"}; !slices.Equal(runs, want) {
		t.Errorf("ran %v, want %v", runs, want)
	}
}
