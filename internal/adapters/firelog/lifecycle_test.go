package firelog

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/internal/ports"
)

const (
	testLogBytes = 64 << 10
	testGrace    = 30 * time.Second
	testDeadline = 5 * time.Second
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	next   int
	timers map[int]fakeTimer
	armed  chan struct{} // capacity 1
}

type fakeTimer struct {
	at time.Time
	f  func()
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Unix(1000, 0), timers: map[int]fakeTimer{}, armed: make(chan struct{}, 1)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) At(at time.Time, f func()) func() bool {
	c.mu.Lock()
	id := c.next
	c.next++
	c.timers[id] = fakeTimer{at, f}
	c.mu.Unlock()
	c.advance(0)
	select {
	case c.armed <- struct{}{}:
	default:
	}
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, ok := c.timers[id]
		delete(c.timers, id)
		return ok
	}
}

func (c *fakeClock) advance(d time.Duration) {
	var due []func()
	c.mu.Lock()
	c.now = c.now.Add(d)
	for id, timer := range c.timers {
		if !timer.at.After(c.now) {
			due = append(due, timer.f)
			delete(c.timers, id)
		}
	}
	c.mu.Unlock()
	for _, f := range due {
		f()
	}
}

func (c *fakeClock) waiting() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers) > 0
}

func newSmallFeed() (*feed, *fakeClock) { return newChunkedFeed(1024) }

func newChunkedFeed(chunkBytes int) (*feed, *fakeClock) {
	clock := newFakeClock()
	return &feed{
		log: New(Config{
			ChunkBytes: chunkBytes, LogBytes: testLogBytes,
			Grace: testGrace, WriteDeadline: testDeadline, Clock: clock,
		}),
		fireNo: map[uint32]uint64{},
	}, clock
}

// flood appends n firings of owner, one per batch, and checks the size of the log.
func (f *feed) flood(t *testing.T, owner string, n int) {
	t.Helper()
	for range n {
		f.append(owner)
		if got := f.log.Stats().LogBytes; got > testLogBytes {
			t.Errorf("seq %d: the log holds %d bytes, limit %d", f.seq, got, testLogBytes)
			return
		}
	}
}

// start runs flood in the background; the channel is closed at its end.
func (f *feed) start(t *testing.T, owner string, n int) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.flood(t, owner, n)
	}()
	return done
}

func await(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout: %s", what)
	}
}

func stillBlocked(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
		t.Fatal("Append did not wait for a live client")
	default:
	}
}

func expectResync(t *testing.T, c ports.Cursor, head uint64) {
	t.Helper()
	out, recv, resync, err := c.Next(t.Context(), nil)
	want := fmt.Sprintf("id: %d\nevent: resync\ndata: {\"head\":%d}\n\n", head, head)
	if err != nil || !resync || len(recv) != 0 || string(out) != want {
		t.Fatalf("got %q, resync=%v, recv=%v, err=%v, want %q", out, resync, recv, err, want)
	}
}

func TestSilentOwnerDoesNotHoldLog(t *testing.T) {
	f, _ := newSmallFeed()
	f.log.Owner("registered")
	open := f.log.Open("quiet", 0, false)
	gone := f.log.Open("gone", 0, false)
	f.append("quiet", "gone") // 1, 2
	expect(t, open, "quiet", 1)
	open.Commit()
	expect(t, gone, "gone", 2)
	gone.Commit()
	gone.Close()

	f.flood(t, "busy", 1000)
	if f.log.Stats().Evicted < 2 {
		t.Fatal("the flood evicted nothing")
	}

	f.append("quiet", "gone", "registered") // 1003 to 1005
	expect(t, open, "quiet", 1003)
	expect(t, f.log.Open("quiet", 1, true), "quiet", 1003)
	expect(t, f.log.Open("gone", 0, false), "gone", 1004)
	expect(t, f.log.Open("registered", 0, false), "registered", 1005)
	expectResync(t, f.log.Open("", 1, true), 1005)
}

func TestSlowClientBlocksButLosesNothing(t *testing.T) {
	const n = 1000
	firings := slices.Repeat([]string{"u1"}, n)
	for _, tc := range []struct {
		owner string
		batch int // n is several times what the log can hold
	}{{"u1", 1}, {"", 1}, {"u1", n}} {
		f, clock := newSmallFeed()
		c := f.log.Open(tc.owner, 0, false)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for batch := range slices.Chunk(firings, tc.batch) {
				f.append(batch...)
			}
		}()
		// The client moves only when Append can do no more.
		appendStops := func() {
			t.Helper()
			select {
			case <-clock.armed:
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatalf("%+v: Append neither waits nor ends, head %d", tc, f.log.Head())
			}
		}
		appendStops()
		stillBlocked(t, done)
		for seq := uint64(1); seq <= n; {
			out, recv, resync, err := c.Next(t.Context(), make([]byte, 0, 4096))
			if err != nil || resync {
				t.Fatalf("%+v, seq %d: resync=%v, err=%v", tc, seq, resync, err)
			}
			var want strings.Builder
			for range recv {
				want.WriteString(wantFrame(seq, "u1"))
				seq++
			}
			if string(out) != want.String() {
				t.Fatalf("%+v: wrong frames before seq %d", tc, seq)
			}
			appendStops()
			clock.advance(testDeadline - 1)
			c.Commit()
			appendStops()
		}
		await(t, "Append ends", done)
		if s := f.log.Stats(); s.Resyncs != 0 || s.BlockedNs == 0 {
			t.Fatalf("stats %+v", s)
		}
	}
}

// Lossy cursors read the chunks that are being evicted: nothing waits for them.
func TestChunkIsNotRecycledDuringCopy(t *testing.T) {
	f := &feed{log: New(Config{ChunkBytes: 1024, LogBytes: 12 << 10}), fireNo: map[uint32]uint64{}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	for range 4 {
		c, err := f.log.OpenLossy("")
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			last := uint64(0)
			for {
				out, recv, _, err := c.Next(ctx, make([]byte, 0, 2048))
				if err != nil {
					return
				}
				for i, frame := range strings.SplitAfter(strings.TrimSuffix(string(out), "\n\n"), "\n\n") {
					var seq uint64
					if _, err := fmt.Sscanf(frame, "id: %d\n", &seq); err != nil || strings.TrimSuffix(frame, "\n\n")+"\n\n" != wantFrame(seq, "u1") {
						t.Errorf("broken frame %q", frame)
						return
					}
					if seq <= last || recv[i] != recvOf(seq) {
						t.Errorf("seq %d after %d, recv %d", seq, last, recv[i])
						return
					}
					last = seq
				}
			}
		})
	}
	for range 30000 {
		f.append("u1")
	}
	cancel()
	wg.Wait()
}

func TestClientWithoutCommitHoldsLogUntilWriteDeadline(t *testing.T) {
	f, clock := newSmallFeed()
	c := f.log.Open("u1", 0, false)
	f.append("u1")
	expect(t, c, "u1", 1)
	done := f.start(t, "u1", 1000)
	await(t, "Append fills the log", clock.armed)
	clock.advance(testDeadline - 1)
	stillBlocked(t, done)
	if n := f.log.Stats().GraceHolders; n != 0 {
		t.Fatalf("%d grace holders before the deadline", n)
	}
	clock.advance(1)
	await(t, "Append goes on after the deadline", done)
	if n := f.log.Stats().GraceHolders; n != 1 {
		t.Fatalf("%d grace holders, want 1", n)
	}

	c.Commit() // the write ended after all, but the rest is gone
	expectResync(t, c, 1001)
	c.Commit()
	f.append("u1")
	expect(t, c, "u1", 1002)
	if s := f.log.Stats(); s.Resyncs != 1 || s.GraceHolders != 0 {
		t.Fatalf("stats %+v", s)
	}
}

func TestGraceHolderEvictedWhenFullGetsResync(t *testing.T) {
	f, clock := newSmallFeed()
	c := f.log.Open("closed", 0, false)
	f.append("closed", "never") // 1, 2
	expect(t, c, "closed", 1)
	done := f.start(t, "busy", 1000)
	await(t, "Append fills the log", clock.armed)
	if n := f.log.Stats().GraceHolders; n != 2 { // "never" and "busy"
		t.Fatalf("%d grace holders, want 2", n)
	}
	c.Close() // releases the log without any time passing
	await(t, "Append goes on after Close", done)

	again := f.log.Open("closed", 0, false)
	expectResync(t, again, 1002)
	again.Close() // not flushed: the next connection has to be told again
	expectResync(t, f.log.Open("closed", 0, false), 1002)
	expectResync(t, f.log.Open("never", 0, false), 1002)
}

func TestReconnectAfterGraceStillInLogHasNoResync(t *testing.T) {
	f, clock := newSmallFeed()
	f.append("never")
	c := f.log.Open("closed", 0, false)
	f.append("closed")
	c.Close()
	clock.advance(testGrace - 1)
	if n := f.log.Stats().GraceHolders; n != 2 {
		t.Fatalf("%d grace holders, want 2", n)
	}
	clock.advance(1)
	if n := f.log.Stats().GraceHolders; n != 0 {
		t.Fatalf("%d grace holders after the grace period", n)
	}
	expect(t, f.log.Open("never", 0, false), "never", 1)
	expect(t, f.log.Open("closed", 0, false), "closed", 2)
}

func TestOwnersWhoNeverReturnLeaveNothingBehind(t *testing.T) {
	f, _ := newSmallFeed()
	for i := range 500 { // one index chunk each would be 30 times the log
		f.flood(t, fmt.Sprintf("u%d", i), 3)
	}
}

func TestLossyCursorNeitherHoldsLogNorResyncs(t *testing.T) {
	f, _ := newSmallFeed()
	f.append("u1")
	open := func(owner string) ports.Cursor {
		c, err := f.log.OpenLossy(owner)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	everyone, u1 := open(""), open("u1")
	newest := func(head uint64) []uint64 {
		seqs := make([]uint64, 20)
		for i := range seqs {
			seqs[i] = head - 19 + uint64(i)
		}
		return seqs
	}
	f.append("u1")
	for _, c := range []ports.Cursor{everyone, u1} {
		expect(t, c, "u1", 2)
	}
	f.flood(t, "u1", 3000) // evicts far past the cursors, which have not committed
	for _, c := range []ports.Cursor{everyone, u1} {
		expect(t, c, "u1", newest(3002)...)
		c.Commit()
	}
	f.append("u1")
	f.flood(t, "u2", 50) // of another owner, so u1 is not behind
	expect(t, u1, "u1", 3003)
	expect(t, everyone, "u2", newest(3053)...)
	if s := f.log.Stats(); s.Resyncs != 0 || s.BlockedNs != 0 || s.GraceHolders != 2 { // u1 and u2
		t.Fatalf("stats %+v", s)
	}
}

func TestCloseReleasesAppendAndCursors(t *testing.T) {
	f, clock := newSmallFeed()
	holder := f.log.Open("u1", 0, false)
	done := f.start(t, "u1", 1000)
	await(t, "Append fills the log", clock.armed)
	idle := f.log.Open("idle", 0, false)
	result := make(chan error, 1)
	go func() {
		_, _, _, err := idle.Next(t.Context(), nil)
		result <- err
	}()
	if err := f.log.Close(); err != nil {
		t.Fatal(err)
	}
	await(t, "Append ends", done)
	if err := <-result; !errors.Is(err, ErrClosed) {
		t.Fatalf("Next of an idle cursor: %v", err)
	}
	frames := uint64(0)
	for {
		_, recv, _, err := holder.Next(t.Context(), make([]byte, 0, 4096))
		if err != nil {
			if !errors.Is(err, ErrClosed) {
				t.Fatal(err)
			}
			break
		}
		frames += uint64(len(recv))
		holder.Commit()
	}
	if s := f.log.Stats(); frames != s.Head || s.Head+s.Dropped != 1000 {
		t.Fatalf("%d frames before the end, stats %+v", frames, s)
	}
}

// client is a reader of the randomized test and its model of what is owed to it.
type client struct {
	log    *Log
	clock  *fakeClock
	rng    *rand.Rand
	plan   []string
	owner  string
	withID bool // reconnects with Last-Event-ID; otherwise it is alone on its owner
	slow   bool

	last      uint64 // the last seq it has seen
	committed uint64 // the owner's position: what was flushed
	resyncs   int
}

// reopen connects again, every other time only after many more firings.
func (c *client) reopen(ctx context.Context) ports.Cursor {
	if c.rng.IntN(2) == 0 {
		back := min(c.log.Head()+c.rng.Uint64N(1500), uint64(len(c.plan)))
		for c.log.Head() < back && ctx.Err() == nil {
			runtime.Gosched()
		}
	}
	return c.open()
}

func (c *client) open() ports.Cursor {
	if !c.withID {
		c.last = c.committed
	}
	return c.log.Open(c.owner, c.last, c.withID)
}

// owed returns the first n seqs above last that belong to the client.
func (c *client) owed(n int) []uint64 {
	var seqs []uint64
	for seq := c.last + 1; seq <= uint64(len(c.plan)) && len(seqs) < n; seq++ {
		if c.owner == "" || c.plan[seq-1] == c.owner {
			seqs = append(seqs, seq)
		}
	}
	return seqs
}

func (c *client) read(ctx context.Context, cur ports.Cursor) error {
	out, recv, resync, err := cur.Next(ctx, make([]byte, 0, c.rng.IntN(6000)>>c.rng.IntN(6)))
	if err != nil {
		return fmt.Errorf("after seq %d, head %d: %w", c.last, c.log.Head(), err)
	}
	if resync {
		c.resyncs++
		if lost := c.owed(1); len(lost) == 0 || lost[0] > c.log.Stats().Evicted {
			return fmt.Errorf("resync after seq %d, but %v is still in the log", c.last, lost)
		}
		_, err = fmt.Sscanf(string(out), "id: %d\nevent: resync", &c.last)
		return err
	}
	seqs := c.owed(len(recv))
	var want strings.Builder
	wantRecv := make([]int64, 0, len(seqs))
	for _, seq := range seqs {
		want.WriteString(wantFrame(seq, c.plan[seq-1]))
		wantRecv = append(wantRecv, recvOf(seq))
	}
	if !slices.Equal(recv, wantRecv) || string(out) != want.String() {
		return fmt.Errorf("after seq %d: got recv %v\n%s\nwant %v\n%s", c.last, recv, out, wantRecv, want.String())
	}
	c.last = seqs[len(seqs)-1]
	return nil
}

// hang returns shortly after the write deadline, while Append is giving up on
// this client and evicting. Time stands still once nothing is left to append.
func (c *client) hang(ctx context.Context) {
	until := c.clock.Now().Add(testDeadline)
	for c.clock.Now().Before(until) && c.log.Head() < uint64(len(c.plan)) && ctx.Err() == nil {
		runtime.Gosched()
	}
	for range c.rng.IntN(100) {
		runtime.Gosched()
	}
}

// run reads until nothing is owed any more. Now and then it closes the cursor,
// abandons it like a connection that hangs in a write, or hangs and then goes on
// with the same cursor.
func (c *client) run(ctx context.Context) error {
	cur := c.open()
	defer func() { cur.Close() }()
	for len(c.owed(1)) > 0 {
		if err := c.read(ctx, cur); err != nil {
			return err
		}
		if c.slow {
			for range c.rng.IntN(200) {
				runtime.Gosched()
			}
		}
		switch c.rng.IntN(20) {
		case 0:
			cur.Close()
			cur = c.reopen(ctx)
		case 1:
			cur = c.reopen(ctx)
		case 2:
			c.hang(ctx)
			fallthrough
		default:
			cur.Commit()
			c.committed = c.last
		}
	}
	return nil
}

func TestEveryReaderGetsItsFiringsOrAResync(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	resyncs := 0
	for round := range uint64(30) {
		rng := rand.New(rand.NewPCG(round, 1))
		plan := make([]string, 3000)
		for i := range plan {
			plan[i] = fmt.Sprintf("u%d", rng.IntN(6))
		}
		// Several firings of one owner in a chunk, so that a client that hung may
		// go on in the very chunk being evicted.
		f, clock := newChunkedFeed(4096)
		for i := range 6 {
			f.log.Owner(fmt.Sprintf("u%d", i))
		}
		clients := make([]*client, 0, 12)
		for i := range cap(clients) {
			c := &client{
				log: f.log, clock: clock, rng: rand.New(rand.NewPCG(round, uint64(i)+2)), plan: plan,
				withID: i >= 3, slow: i%2 == 0,
			}
			if i < 10 { // u0 to u2 belong to the clients without Last-Event-ID, the last two see all
				c.owner = fmt.Sprintf("u%d", min(i, 3+i%3))
			}
			clients = append(clients, c)
		}
		var wg sync.WaitGroup
		for i, c := range clients {
			wg.Go(func() {
				if err := c.run(ctx); err != nil {
					t.Errorf("round %d, client %d, owner %q: %v", round, i, c.owner, err)
					cancel()
				}
			})
		}
		// Time passes only while Append waits, and slowly compared with the readers.
		timeUp := make(chan struct{})
		var ticking sync.WaitGroup
		ticking.Go(func() {
			for {
				select {
				case <-timeUp:
					return
				default:
					if clock.waiting() {
						clock.advance(testDeadline / 1000)
					}
					runtime.Gosched()
				}
			}
		})
		for rest := plan; len(rest) > 0 && ctx.Err() == nil; {
			n := min(1+rng.IntN(40), len(rest))
			f.append(rest[:n]...)
			rest = rest[n:]
			if got := f.log.Stats().LogBytes; got > testLogBytes {
				t.Errorf("round %d: the log holds %d bytes", round, got)
			}
		}
		wg.Wait()
		close(timeUp)
		ticking.Wait()
		for _, c := range clients {
			resyncs += c.resyncs
		}
		if t.Failed() {
			return
		}
	}
	if resyncs == 0 {
		t.Error("no round evicted anything a client had missed")
	}
}
