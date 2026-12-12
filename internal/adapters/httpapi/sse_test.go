package httpapi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
	"td-alerts/internal/race"
)

func frameOf(seq uint64, owner string) string {
	return fmt.Sprintf("id: %d\ndata: {\"owner\":%q,\"pad\":%q,\"emit_ns\":7}\n\n", seq, owner, strings.Repeat("x", int(seq%300)))
}

// feed appends firings with one slot per owner.
type feed struct {
	log    *firelog.Log
	seq    uint64
	fireNo map[uint32]uint64
}

func newFeed() *feed { return newFeedWith(firelog.Config{ChunkBytes: 1 << 16}) }

func newFeedWith(cfg firelog.Config) *feed {
	return &feed{log: firelog.New(cfg), fireNo: map[uint32]uint64{}}
}

// append adds one firing per recv, all in one batch.
func (f *feed) append(owner string, recv ...int64) {
	b := &domain.FiringBatch{}
	idx := f.log.Owner(owner)
	for _, at := range recv {
		f.seq++
		f.fireNo[idx]++
		payload := fmt.Sprintf(`{"owner":%q,"pad":%q`, owner, strings.Repeat("x", int(f.seq%300)))
		b.Metas = append(b.Metas, domain.FiringMeta{
			FireNo: f.fireNo[idx], Recv: at, Slot: idx, Owner: idx,
			Off: uint32(len(b.Payload)), Len: uint32(len(payload)),
		})
		b.Payload = append(b.Payload, payload...)
	}
	f.log.Append(b, 7)
}

func streamDeps(f *feed) Deps {
	return Deps{Journal: f.log, RecordLatency: func([]int64, int64) {}}
}

func serve(t *testing.T, d Deps) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = NewServer("", New(d))
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.URL
}

// recorder never makes a writer wait, so it needs no deadlines.
type recorder struct{ *httptest.ResponseRecorder }

func newRecorder() recorder { return recorder{httptest.NewRecorder()} }

func (recorder) SetWriteDeadline(time.Time) error { return nil }

// hooked calls written after every write of firings.
type hooked struct {
	recorder
	written func()
}

func (h hooked) Write(p []byte) (int, error) {
	n, err := h.recorder.Write(p)
	if n > 0 {
		h.written()
	}
	return n, err
}

// connect opens a stream; header "" sends no Last-Event-ID.
func connect(ctx context.Context, url, header string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	if header != "" {
		req.Header.Set("Last-Event-ID", header)
	}
	return http.DefaultClient.Do(req)
}

func readFrame(r *bufio.Reader) (string, error) {
	var frame strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", err
		}
		frame.WriteString(line)
		if line == "\n" {
			return frame.String(), nil
		}
	}
}

// follow plays a client whose connection breaks after a random number of bytes
// and which resumes after the last complete frame.
func follow(ctx context.Context, base, owner string, plan []string, rng *rand.Rand) error {
	var want []uint64
	for i, o := range plan {
		if owner == "" || owner == o {
			want = append(want, uint64(i+1))
		}
	}
	last := uint64(0)
	session := func() error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		url, header := base+"/alerts/stream?owner="+owner, strconv.FormatUint(last, 10)
		if rng.IntN(2) == 0 {
			url, header = url+"&last_event_id="+header, ""
		}
		resp, err := connect(ctx, url, header)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		body := bufio.NewReader(io.LimitReader(resp.Body, rng.Int64N(400_000)))
		for len(want) > 0 {
			got, err := readFrame(body)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("waiting for seq %d: %w", want[0], err)
			}
			if expected := frameOf(want[0], plan[want[0]-1]); got != expected {
				return fmt.Errorf("got %q, want %q", got, expected)
			}
			last = want[0]
			want = want[1:]
		}
		return nil
	}
	for len(want) > 0 {
		if err := session(); err != nil {
			return fmt.Errorf("owner %q: %w", owner, err)
		}
	}
	return nil
}

func TestReconnectIsExactlyOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	rng := rand.New(rand.NewPCG(1, 0))
	plan := make([]string, 20_000)
	for i := range plan {
		plan[i] = fmt.Sprintf("u%d", rng.IntN(3))
	}
	f := newFeed()
	url := serve(t, streamDeps(f))
	var wg sync.WaitGroup
	for i := range uint64(12) {
		wg.Go(func() {
			owner := ""
			if i%4 != 0 {
				owner = fmt.Sprintf("u%d", i%3)
			}
			if err := follow(ctx, url, owner, plan, rand.New(rand.NewPCG(2, i))); err != nil {
				t.Error(err)
			}
		})
	}
	for i, owner := range plan {
		f.append(owner, 1)
		if i%100 == 0 {
			time.Sleep(time.Duration(rng.IntN(2000)) * time.Microsecond)
		}
	}
	wg.Wait()
}

func TestWithoutLastEventIDResumesAfterWhatWasFlushed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFeed()
		d := streamDeps(f)
		var recorded []int64
		d.RecordLatency = func(recv []int64, _ int64) { recorded = append(recorded, recv...) }
		h := New(d)
		// session returns what one connection receives until everything is idle.
		session := func(method string) string {
			ctx, cancel := context.WithCancel(t.Context())
			w := newRecorder()
			go h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, "/alerts/stream?owner=u1", http.NoBody))
			synctest.Wait()
			cancel()
			synctest.Wait()
			return w.Body.String()
		}
		f.append("u1", 10, 0, 30)
		session(http.MethodHead) // delivers nothing, so it must not move the cursor
		if got := session(http.MethodGet); got != frameOf(1, "u1")+frameOf(2, "u1")+frameOf(3, "u1") {
			t.Fatalf("first connection: %q", got)
		}
		f.append("u1", 40)
		if got := session(http.MethodGet); got != frameOf(4, "u1") {
			t.Fatalf("second connection: %q", got)
		}
		if len(recorded) > 0 {
			t.Fatalf("recorded %v of alerts that waited for a connection", recorded)
		}
	})
}

// Alerts that waited for the client to connect say nothing about the engine. What a
// connected client is behind must count, also while it catches up.
func TestLatencyIsThatOfAlertsSinceTheConnection(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := newFeed()
	d := streamDeps(f)
	var recorded []int64
	d.RecordLatency = func(recv []int64, _ int64) { recorded = append(recorded, recv...) }
	f.append("u1", slices.Repeat([]int64{1}, 4000)...) // more than one write
	writes, got := 0, newRecorder()
	New(d).ServeHTTP(hooked{got, func() {
		if writes++; writes == 1 {
			f.append("u1", 10, 0, 30)
			f.append("u1", 40)
		}
		if strings.HasSuffix(got.Body.String(), frameOf(f.seq, "u1")) {
			cancel()
		}
	}}, httptest.NewRequestWithContext(ctx, http.MethodGet, "/alerts/stream?last_event_id=0", http.NoBody))
	if want := []int64{10, 30, 40}; !slices.Equal(recorded, want) || writes < 2 {
		t.Errorf("recorded %v in %d writes, want %v", recorded, writes, want)
	}
}

func TestHeartbeatsRacingWithFirings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := newFeed()
		w := newRecorder()
		go New(streamDeps(f)).ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/alerts/stream", http.NoBody))
		time.Sleep(15 * time.Second)
		synctest.Wait()
		var want strings.Builder
		for seq := range uint64(500) {
			f.append("u1", 1)
			want.WriteString(frameOf(seq+1, "u1"))
			// The next append and the heartbeat timer become runnable at the same instant.
			time.Sleep(15 * time.Second)
		}
		cancel()
		synctest.Wait()
		got := w.Body.String()
		if !strings.HasPrefix(got, ": hb\n\n") {
			t.Errorf("no heartbeat in the first 15 s: %.40q", got)
		}
		if strings.ReplaceAll(got, ": hb\n\n", "") != want.String() {
			t.Error("firings were lost or repeated")
		}
	})
}

func TestBusyStreamEndsWithItsRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f := newFeed()
	writes := 0
	w := hooked{newRecorder(), func() {
		if writes++; writes == 3 {
			cancel()
		}
		if writes < 100 {
			f.append("u1", 1) // the next call of Next never has to wait
		}
	}}
	f.append("u1", 1)
	New(streamDeps(f)).ServeHTTP(w,
		httptest.NewRequestWithContext(ctx, http.MethodGet, "/alerts/stream?last_event_id=0", http.NoBody))
	if writes != 3 {
		t.Fatalf("%d writes, want none after the request ended at 3", writes)
	}
}

func TestStreamEndsWhenItHasDeliveredACompleteJournal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		complete, finish := context.WithCancel(t.Context())
		f := newFeed()
		d := streamDeps(f)
		d.Complete = complete
		var want strings.Builder
		burst := func() { // more than one write
			f.append("u1", slices.Repeat([]int64{1}, 4000)...)
			for seq := f.seq - 3999; seq <= f.seq; seq++ {
				want.WriteString(frameOf(seq, "u1"))
			}
		}
		writes := 0
		behind := func() { // the busy stream is behind when the journal ends
			if writes++; writes == 1 {
				burst()
				finish()
			}
		}
		h := New(d)
		// The second stream is idle when the journal ends, the third one starts later.
		busy, idle, late := newRecorder(), newRecorder(), newRecorder()
		get := func(query string) *http.Request {
			return httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/alerts/stream"+query, http.NoBody)
		}
		ended := make(chan struct{})
		go func() { h.ServeHTTP(idle, get("?owner=u2")); close(ended) }()
		synctest.Wait()
		burst()
		h.ServeHTTP(hooked{busy, behind}, get("?last_event_id=0"))
		<-ended
		h.ServeHTTP(late, get("?last_event_id=0"))
		if busy.Body.String() != want.String() || late.Body.String() != want.String() {
			t.Errorf("busy stream got %d bytes, late one %d, want %d", busy.Body.Len(), late.Body.Len(), want.Len())
		}
		if idle.Body.Len() != 0 {
			t.Errorf("idle stream got %q", idle.Body)
		}
	})
}

// racingLog makes the first Next of a cursor look at the log, then calls between, and
// then notice the end of its context before it notices what between has appended.
type racingLog struct {
	*firelog.Log
	between func()
}

type racingCursor struct {
	ports.Cursor
	between func()
}

func (l racingLog) Open(owner string, last uint64, hasLast bool) ports.Cursor {
	return &racingCursor{l.Log.Open(owner, last, hasLast), l.between}
}

func (c *racingCursor) Next(ctx context.Context, dst []byte) ([]byte, []int64, bool, error) {
	if between := c.between; between != nil {
		c.between = nil
		between()
		<-ctx.Done()
		return dst[:0], nil, false, ctx.Err()
	}
	return c.Cursor.Next(ctx, dst)
}

func TestAppendJustBeforeTheEndIsDelivered(t *testing.T) {
	complete, finish := context.WithCancel(t.Context())
	f := newFeed()
	d := streamDeps(f)
	d.Complete = complete
	d.Journal = racingLog{f.log, func() { f.append("u1", 1); finish() }}
	w := newRecorder()
	New(d).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/alerts/stream?owner=u1", http.NoBody))
	if w.Body.String() != frameOf(1, "u1") {
		t.Errorf("got %q", w.Body)
	}
}

func TestStuckClientReleasesAfterDeadline(t *testing.T) {
	const deadline = 100 * time.Millisecond
	f := newFeedWith(firelog.Config{LogBytes: 1 << 20, WriteDeadline: deadline})
	d := streamDeps(f)
	d.WriteDeadline = deadline
	h, ended := New(d), make(chan struct{}, 2)
	srv := httptest.NewUnstartedServer(nil)
	srv.Config = NewServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		ended <- struct{}{}
	}))
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	url := srv.URL + "/alerts/stream?owner=u1"
	stuck, err := connect(ctx, url, "") // its body is not read until the server has given up
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stuck.Body.Close() }()

	released := make(chan struct{})
	go func() {
		defer close(released)
		for range 200 { // 36 MB, more than the log and the socket buffers hold
			f.append("u1", slices.Repeat([]int64{1}, 1000)...)
		}
	}()
	for what, done := range map[string]<-chan struct{}{"Append": released, "the handler": ended} {
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatalf("%s still waits for the client", what)
		}
	}
	if f.log.Stats().BlockedNs == 0 {
		t.Error("the client never held the log")
	}

	last, body := uint64(0), bufio.NewReader(stuck.Body)
	for {
		got, err := readFrame(body)
		if errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if last++; got != frameOf(last, "u1") {
			t.Fatalf("got %q, want seq %d", got, last)
		}
	}
	back, err := connect(ctx, url, strconv.FormatUint(last, 10))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = back.Body.Close() }()
	got, err := readFrame(bufio.NewReader(back.Body))
	if want := fmt.Sprintf("id: %d\nevent: resync\ndata: {\"head\":%[1]d}\n\n", f.seq); err != nil || got != want {
		t.Fatalf("after seq %d: %q, %v, want %q", last, got, err, want)
	}
}

// pipes is a listener for connections within a synctest bubble.
type pipes chan net.Conn

func (p pipes) Accept() (net.Conn, error) {
	if c, ok := <-p; ok {
		return c, nil
	}
	return nil, net.ErrClosed
}
func (p pipes) Close() error { close(p); return nil }
func (pipes) Addr() net.Addr { return &net.TCPAddr{} }

// The deadline of the last write must not break the end of the response.
func TestStreamIdleForLongerThanTheDeadlineEndsProperly(t *testing.T) {
	t.Run("complete journal", func(t *testing.T) { testIdleStreamEnds(t, false) })
	t.Run("journal closed early", func(t *testing.T) { testIdleStreamEnds(t, true) })
}

func testIdleStreamEnds(t *testing.T, closeJournal bool) {
	synctest.Test(t, func(t *testing.T) {
		complete, finish := context.WithCancel(t.Context())
		defer finish()
		f := newFeed()
		d := streamDeps(f)
		d.Complete, d.WriteDeadline = complete, 5*time.Second
		listener := make(pipes)
		srv := NewServer("", New(d))
		go func() { _ = srv.Serve(listener) }()
		defer func() { _ = srv.Close() }()
		transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			listener <- server
			return client, nil
		}}
		defer transport.CloseIdleConnections()
		resp, err := (&http.Client{Transport: transport}).Get("http://engine/alerts/stream?owner=u1")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		time.Sleep(6 * time.Second)
		if closeJournal {
			_ = f.log.Close()
		} else {
			finish()
		}
		if got, err := io.ReadAll(resp.Body); err != nil || len(got) > 0 {
			t.Errorf("got %q, %v", got, err)
		}
	})
}

func TestLossyStreamIsASampleWithoutSideEffects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFeed()
		d := streamDeps(f)
		d.RecordLatency = func([]int64, int64) { t.Error("a latency was recorded") }
		f.append("rare", 1) // seq 1 is for the owner's real connection
		h := New(d)
		ctx, cancel := context.WithCancel(t.Context())
		all, rare := newRecorder(), newRecorder()
		for query, w := range map[string]recorder{"?lossy=1&last_event_id=0": all, "?lossy=1&owner=rare": rare} {
			go h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/alerts/stream"+query, http.NoBody))
		}
		synctest.Wait()
		const seconds = 40 // longer than two heartbeats, which a busy stream must not need
		var want strings.Builder
		for range seconds {
			f.append("rare", 1)
			want.WriteString(frameOf(f.seq, "rare"))
			for range 100 {
				f.append("busy", slices.Repeat([]int64{1}, 50)...)
				time.Sleep(10 * time.Millisecond)
			}
		}
		cancel()
		synctest.Wait()
		if got := strings.ReplaceAll(rare.Body.String(), ": hb\n\n", ""); got != want.String() {
			t.Errorf("the owner who was never behind got %d bytes, want %d", len(got), want.Len())
		}
		if n := strings.Count(all.Body.String(), "\ndata: "); n < seconds*100 || n > seconds*200+20 {
			t.Errorf("%d alerts in %d s", n, seconds)
		}

		d.RecordLatency = func([]int64, int64) {}
		first := newRecorder()
		ctx, cancel = context.WithCancel(t.Context())
		go New(d).ServeHTTP(first, httptest.NewRequestWithContext(ctx, http.MethodGet, "/alerts/stream?owner=rare", http.NoBody))
		synctest.Wait()
		cancel()
		synctest.Wait()
		if first.Body.String() != frameOf(1, "rare")+want.String() {
			t.Error("the lossy stream has moved the owner's cursor")
		}
	})
}

func TestUnusedConnectionDoesNotDelayShutdown(t *testing.T) {
	srv := NewServer("", New(streamDeps(newFeed())))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(listener) }()
	unused, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unused.Close() }()
	// Connections are accepted in order, so the server knows the first one after this.
	resp, err := http.Get("http://" + listener.Addr().String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second) // net/http itself waits 5 s
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Error(err)
	}
}

func TestStreamRejections(t *testing.T) {
	f := newFeed()
	d := streamDeps(f)
	d.MaxOwners = 2
	store := openStore(t)
	if err := store.Put(t.Context(), []*domain.Rule{{ID: "r", Owner: "u4"}}); err != nil {
		t.Fatal(err)
	}
	d.Store = store
	url := serve(t, d) + "/alerts/stream"
	head, err := http.Head(url + "?owner=u5") // must not count as an owner
	if err != nil {
		t.Fatal(err)
	}
	_ = head.Body.Close()
	for _, c := range []struct {
		query, header string
		status        int
	}{
		{"?owner=u1", "x", http.StatusBadRequest},
		{"?owner=u1&last_event_id=-1", "", http.StatusBadRequest},
		{"?owner=u1&last_event_id=x", "0", http.StatusOK}, // the header wins
		{"?owner=u2", "", http.StatusOK},
		{"?owner=u3", "", http.StatusServiceUnavailable},
		{"?owner=u4", "", http.StatusOK}, // has a rule
		{"?owner=u1", "", http.StatusOK},
		{"", "", http.StatusOK},
	} {
		resp, err := connect(t.Context(), url+c.query, c.header)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != c.status {
			t.Errorf("%q with header %q: %d, want %d", c.query, c.header, resp.StatusCode, c.status)
		}
	}
}

type discard struct{ http.ResponseWriter }

func (discard) Write(p []byte) (int, error)      { return len(p), nil }
func (discard) Flush()                           {}
func (discard) SetWriteDeadline(time.Time) error { return nil }

func TestDeliverDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	log := firelog.New(firelog.Config{ChunkBytes: 16 << 20})
	b := &domain.FiringBatch{Payload: []byte(`{"rule_id":"x"`)}
	for i := range uint32(128) {
		b.Metas = append(b.Metas, domain.FiringMeta{
			Recv: int64(i % 3), Slot: i, Owner: log.Owner(strconv.Itoa(int(i))), Len: uint32(len(b.Payload)),
		})
	}
	var recorded int
	s := newStream(discard{}, time.Second)
	s.cursor = log.Open("", 0, false)
	s.record = func(recv []int64, _ int64) {
		recorded += len(recv)
		if slices.Contains(recv, 0) {
			t.Error("an insertion firing was recorded")
		}
	}
	if n := testing.AllocsPerRun(200, func() {
		for i := range b.Metas {
			b.Metas[i].FireNo++
		}
		log.Append(b, 1)
		if err := s.deliver(t.Context()); err != nil {
			t.Fatal(err)
		}
	}); n != 0 || recorded != 201*85 {
		t.Fatalf("%v allocations per batch, %d latencies", n, recorded)
	}
}
