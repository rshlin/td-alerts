package httpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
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

// system is the API with a real engine and store, in a synctest bubble.
type system struct {
	client
	engine  *app.Engine
	store   *rulestore.Store
	journal heldJournal
	release func() // lets the journal go on and waits until everything is idle
	n       int    // ticks sent
}

func newSystem(t *testing.T) *system {
	t.Helper()
	s := &system{store: openStore(t), journal: heldJournal{firelog.New(firelog.Config{}), make(chan struct{})}}
	open := sync.OnceFunc(func() { close(s.journal.release) })
	s.release = func() { open(); synctest.Wait() }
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
		s.release()
		cancel()
		if err := <-done; err != nil {
			s.t.Error(err)
		}
	})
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
