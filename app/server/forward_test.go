package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"td-alerts/app/api"
)

// fakeOwner reports a fixed owner of the EVAL shard and remembers the symbol it was asked about.
type fakeOwner struct {
	url   string
	self  bool
	err   error
	asked atomic.Value
}

func (o *fakeOwner) OwnerURL(symbol string) (string, bool, error) {
	o.asked.Store(symbol)
	return o.url, o.self, o.err
}

// localEval applies /eval/ticks locally by answering 200 with the number of ticks.
type localEval struct {
	Controllers
	calls *atomic.Int32
}

func (p localEval) EvalTicks(_ context.Context, req api.EvalTicksRequestObject) (api.EvalTicksResponseObject, error) {
	p.calls.Add(1)
	return api.EvalTicks200JSONResponse{Accepted: len(req.Body.Ticks)}, nil
}

// forwardingRouter is a router that asks owner where EVAL lives.
func forwardingRouter(t *testing.T, cfg Config, ssi api.StrictServerInterface, owner EvalOwner) http.Handler {
	t.Helper()
	r, err := newRouter(cfg, slog.New(slog.DiscardHandler), ssi, WithEvalForwarding(owner, "pod-a"))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// unreachable is a server that fails the test when anything reaches it.
func unreachable(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("request %s %s reached a server it must not reach", r.Method, r.URL)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func post(h http.Handler, target, body string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const ticksBody = `{"ticks":[{"symbol":"EVAL:A","price":1.5,"timestamp":"2026-12-12T15:00:00Z"}]}`

func TestEvalTicksNonOwnerForwardsToTheOwner(t *testing.T) {
	type seen struct {
		method, uri, body string
		header            http.Header
	}
	got := make(chan seen, 1)
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.URL.RequestURI(), string(b), r.Header.Clone()}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Owner", "pod-b")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"accepted":1}`)
	}))
	t.Cleanup(owner.Close)
	o := &fakeOwner{url: owner.URL + "/"}
	var calls atomic.Int32
	h := forwardingRouter(t, testConfig, localEval{stubs(), &calls}, o)

	rec := post(h, "/eval/ticks?trace=1", ticksBody, map[string]string{"X-Custom": "kept", "X-Request-ID": "req-1"})

	if rec.Code != http.StatusOK || rec.Body.String() != `{"accepted":1}` {
		t.Fatalf("response = %d %s, want the owner's 200 {\"accepted\":1}", rec.Code, rec.Body)
	}
	if rec.Header().Get("X-Owner") != "pod-b" || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("response headers = %v, want the owner's", rec.Header())
	}
	if calls.Load() != 0 {
		t.Errorf("the non-owner applied the request locally %d times", calls.Load())
	}
	if s, _ := o.asked.Load().(string); s != "EVAL" {
		t.Errorf("OwnerURL asked for %q, want EVAL", s)
	}
	s := <-got
	if s.method != http.MethodPost || s.uri != "/eval/ticks?trace=1" || s.body != ticksBody {
		t.Errorf("owner got %s %s %s, want POST /eval/ticks?trace=1 with the original body", s.method, s.uri, s.body)
	}
	for k, want := range map[string]string{"X-Forwarded-By": "pod-a", "X-Custom": "kept", "X-Request-Id": "req-1", "Content-Type": "application/json"} {
		if v := s.header.Get(k); v != want {
			t.Errorf("owner got %s = %q, want %q", k, v, want)
		}
	}
}

func TestEvalTicksOwnerPassesItsValidationErrorThroughUnchanged(t *testing.T) {
	var hits atomic.Int32
	ownerRouter := newTestRouter(t, stubs())
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		ownerRouter.ServeHTTP(w, r)
	}))
	t.Cleanup(owner.Close)
	var calls atomic.Int32
	h := forwardingRouter(t, testConfig, localEval{stubs(), &calls}, &fakeOwner{url: owner.URL})

	for _, body := range []string{`{"ticks":[]}`, `{"ticks":[{"symbol":"EVAL:A"}]}`, `not json`} {
		direct := post(newTestRouter(t, stubs()), "/eval/ticks", body, nil)
		if direct.Code != http.StatusBadRequest {
			t.Fatalf("%s: direct status = %d, want 400", body, direct.Code)
		}
		forwarded := post(h, "/eval/ticks", body, nil)
		if forwarded.Code != direct.Code || !bytes.Equal(forwarded.Body.Bytes(), direct.Body.Bytes()) {
			t.Errorf("%s: forwarded = %d %s, want the owner's %d %s", body, forwarded.Code, forwarded.Body, direct.Code, direct.Body)
		}
	}
	if hits.Load() != 3 || calls.Load() != 0 {
		t.Errorf("owner served %d requests and the non-owner applied %d, want 3 and 0", hits.Load(), calls.Load())
	}
}

func TestEvalTicksSelfIsAppliedLocally(t *testing.T) {
	for _, header := range []map[string]string{nil, {"X-Forwarded-By": "pod-b"}} {
		var calls atomic.Int32
		h := forwardingRouter(t, testConfig, localEval{stubs(), &calls}, &fakeOwner{url: unreachable(t).URL, self: true})
		rec := post(h, "/eval/ticks", ticksBody, header)
		if rec.Code != http.StatusOK || rec.Body.String() != "{\"accepted\":1}\n" || calls.Load() != 1 {
			t.Errorf("headers %v: response = %d %q after %d local calls, want a local 200", header, rec.Code, rec.Body, calls.Load())
		}
	}
}

// assertRetryable503 requires a 503 with a JSON error and a Retry-After.
func assertRetryable503(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %s, want 503", rec.Code, rec.Body)
	}
	errorMessage(t, rec.Body.Bytes())
	if rec.Header().Get("Retry-After") == "" {
		t.Error("503 without Retry-After")
	}
}

func TestEvalTicksOwnerDownIs503(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	url := down.URL
	down.Close()
	var calls atomic.Int32
	h := forwardingRouter(t, testConfig, localEval{stubs(), &calls}, &fakeOwner{url: url})

	assertRetryable503(t, post(h, "/eval/ticks", ticksBody, nil))
	if calls.Load() != 0 {
		t.Errorf("applied locally %d times while the owner was down", calls.Load())
	}
}

func TestEvalTicksSlowOwnerTimesOutWith503(t *testing.T) {
	release := make(chan struct{})
	owner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(owner.Close)
	t.Cleanup(func() { close(release) })
	cfg := testConfig
	cfg.ForwardTimeout = 50 * time.Millisecond
	var calls atomic.Int32
	h := forwardingRouter(t, cfg, localEval{stubs(), &calls}, &fakeOwner{url: owner.URL})

	start := time.Now()
	assertRetryable503(t, post(h, "/eval/ticks", ticksBody, nil))
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("forwarding took %v, want it bounded by the timeout", d)
	}
}

func TestEvalTicksNoOwnerIs503(t *testing.T) {
	var calls atomic.Int32
	h := forwardingRouter(t, testConfig, localEval{stubs(), &calls}, &fakeOwner{err: errors.New("no lease holder")})

	assertRetryable503(t, post(h, "/eval/ticks", ticksBody, nil))
	if calls.Load() != 0 {
		t.Errorf("applied locally %d times without an owner", calls.Load())
	}
}

func TestEvalTicksForwardedRequestOnANonOwnerIs503(t *testing.T) {
	var calls atomic.Int32
	h := forwardingRouter(t, testConfig, localEval{stubs(), &calls}, &fakeOwner{url: unreachable(t).URL})

	assertRetryable503(t, post(h, "/eval/ticks", ticksBody, map[string]string{"X-Forwarded-By": "pod-b"}))
	if calls.Load() != 0 {
		t.Errorf("a forwarded request was applied locally %d times on a non-owner", calls.Load())
	}
}

func TestEvalTicksForwardingKeepsTheBodyLimit(t *testing.T) {
	h := forwardingRouter(t, testConfig, stubs(), &fakeOwner{url: unreachable(t).URL})

	rec := post(h, "/eval/ticks", `{"ticks":["`+strings.Repeat("x", int(testConfig.MaxBodyBytes))+`"]}`, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d %s, want 413", rec.Code, rec.Body)
	}
	errorMessage(t, rec.Body.Bytes())
}

func TestOnlyEvalTicksForwards(t *testing.T) {
	h := forwardingRouter(t, testConfig, stubs(), &fakeOwner{url: unreachable(t).URL})

	rec := post(h, "/users/u1/rules", `{}`, map[string]string{"X-Forwarded-By": "pod-b"})
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("POST /users/u1/rules = 503 %s, want it handled locally", rec.Body)
	}
}
