package firelog

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
	"td-alerts/internal/race"
)

const emitNS = 777

// payload varies in length; every 97th is larger than a test chunk.
func payload(seq uint64, owner string) string {
	pad := int(seq % 200)
	if seq%97 == 0 {
		pad = 2000
	}
	return fmt.Sprintf(`{"owner":%q,"pad":%q`, owner, strings.Repeat("x", pad))
}

func wantFrame(seq uint64, owner string) string {
	return fmt.Sprintf("id: %d\ndata: %s,\"emit_ns\":%d}\n\n", seq, payload(seq, owner), emitNS)
}

func recvOf(seq uint64) int64 { return int64(seq) * 10 }

// session is a cursor and what was in the log when it was opened: at least the firings up
// to before and at most those up to after.
type session struct {
	ports.Cursor
	before, after uint64
}

func open(log *Log, owner string, last uint64, hasLast bool) session {
	s := session{before: log.Head()}
	s.Cursor = log.Open(owner, last, hasLast)
	s.after = log.Head()
	return s
}

// checkRecv wants a receive time for exactly the firings that are newer than the session.
func (s *session) checkRecv(seq uint64, recv int64) error {
	old, live := seq <= s.after && recv == 0, seq > s.before && recv == recvOf(seq)
	if !old && !live {
		return fmt.Errorf("seq %d: recv %d, opened at %d to %d", seq, recv, s.before, s.after)
	}
	return nil
}

// feed appends firings with one slot per owner.
type feed struct {
	log    *Log
	seq    uint64
	fireNo map[uint32]uint64
}

func newFeed() *feed {
	return &feed{log: New(Config{ChunkBytes: 1024}), fireNo: map[uint32]uint64{}}
}

func (f *feed) append(owners ...string) {
	b := &domain.FiringBatch{}
	for _, name := range owners {
		f.seq++
		idx := f.log.Owner(name)
		f.fireNo[idx]++
		p := payload(f.seq, name)
		b.Metas = append(b.Metas, domain.FiringMeta{
			FireNo: f.fireNo[idx], Recv: recvOf(f.seq), Slot: idx, Owner: idx,
			Off: uint32(len(b.Payload)), Len: uint32(len(p)),
		})
		b.Payload = append(b.Payload, p...)
	}
	f.log.Append(b, emitNS)
}

// follow plays a client that resumes after last, breaks off at random points,
// also in the middle of what Next returned, and reconnects with the last id it saw.
func follow(ctx context.Context, log *Log, plan []string, owner string, last uint64, rng *rand.Rand) error {
	var want []uint64
	for i, o := range plan {
		if seq := uint64(i + 1); seq > last && (owner == "" || owner == o) {
			want = append(want, seq)
		}
	}
	c := open(log, owner, last, true)
	defer func() { c.Close() }()
	for len(want) > 0 {
		dst := make([]byte, rng.IntN(1500))
		out, recv, resync, err := c.Next(ctx, dst)
		if err != nil {
			return fmt.Errorf("owner %q waits for seq %d, head %d: %w", owner, want[0], log.Head(), err)
		}
		if resync || len(recv) == 0 || len(recv) > len(want) {
			return fmt.Errorf("owner %q: resync=%v, %d frames, %d expected", owner, resync, len(recv), len(want))
		}
		if len(out) > cap(dst) && len(recv) > 1 {
			return fmt.Errorf("%d frames, %d bytes in a buffer of %d", len(recv), len(out), cap(dst))
		}
		var frames strings.Builder
		for i, r := range recv {
			frames.WriteString(wantFrame(want[i], plan[want[i]-1]))
			if err := c.checkRecv(want[i], r); err != nil {
				return err
			}
		}
		if string(out) != frames.String() {
			return fmt.Errorf("owner %q from seq %d: got\n%s\nwant\n%s", owner, want[0], out, frames.String())
		}
		seen := len(recv)
		broken := rng.IntN(4) == 0
		if broken {
			seen = rng.IntN(len(recv) + 1)
		}
		if seen > 0 {
			last = want[seen-1]
			want = want[seen:]
		}
		if broken {
			c.Close()
			c = open(log, owner, last, true)
		} else {
			c.Commit()
		}
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if out, _, _, err := c.Next(ended, nil); err == nil {
		return fmt.Errorf("owner %q: after its last firing: %s", owner, out)
	}
	return nil
}

func TestCursorsSeeEveryFiringOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// Many short rounds: only the last append of a round can expose a lost
	// wake-up, any later one would hide it.
	for round := range uint64(100) {
		rng := rand.New(rand.NewPCG(round, 0))
		size := 300
		if round%25 == 0 {
			size = 8 * indexChunkLen // about two index chunks per owner
		}
		plan := make([]string, size)
		for i := range plan {
			plan[i] = fmt.Sprintf("u%d", rng.IntN(4))
		}
		f := newFeed()
		var wg sync.WaitGroup
		for i := range uint64(12) {
			wg.Go(func() {
				rng := rand.New(rand.NewPCG(round, i+1))
				owner := ""
				if i%3 != 0 {
					owner = fmt.Sprintf("u%d", rng.IntN(4))
				}
				time.Sleep(time.Duration(rng.IntN(300)) * time.Microsecond)
				if err := follow(ctx, f.log, plan, owner, rng.Uint64N(f.log.Head()+1), rng); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		for rest := plan; len(rest) > 0; {
			n := min(1+rng.IntN(20), len(rest))
			f.append(rest[:n]...)
			rest = rest[n:]
			if rng.IntN(4) == 0 {
				time.Sleep(time.Duration(rng.IntN(50)) * time.Microsecond)
			}
		}
		wg.Wait()
		if f.log.Head() != uint64(len(plan)) || f.log.Stats().FireNoErrors != 0 {
			t.Fatalf("round %d: head %d, violations %d", round, f.log.Head(), f.log.Stats().FireNoErrors)
		}
		if t.Failed() {
			return
		}
	}
}

// expect reads one Next and compares it with the frames of seqs, all of owner.
func expect(t *testing.T, c ports.Cursor, owner string, seqs ...uint64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out, _, resync, err := c.Next(ctx, make([]byte, 0, 1<<16))
	if err != nil || resync {
		t.Fatalf("resync=%v, err=%v", resync, err)
	}
	var want strings.Builder
	for _, seq := range seqs {
		want.WriteString(wantFrame(seq, owner))
	}
	if string(out) != want.String() {
		t.Fatalf("got\n%s\nwant\n%s", out, want.String())
	}
}

func TestOpenWithoutLastEventID(t *testing.T) {
	f := newFeed()
	f.append("other")
	f.log.Owner("u1")
	f.append("u1", "other", "u1") // 2, 4

	everyone := f.log.Open("", 0, false)
	stranger := f.log.Open("new", 0, false)
	fast := f.log.Open("u1", 0, false)
	slow := f.log.Open("u1", 0, false)
	expect(t, slow, "u1", 2, 4)
	expect(t, fast, "u1", 2, 4)
	fast.Commit()
	f.append("u1") // 5
	expect(t, everyone, "u1", 5)
	expect(t, fast, "u1", 5)
	fast.Close() // 5 was not flushed
	slow.Commit()
	slow.Close()

	again := f.log.Open("u1", 0, false)
	expect(t, again, "u1", 5)
	again.Commit()
	late := f.log.Open("u1", 0, true)
	expect(t, late, "u1", 2, 4, 5)
	f.append("u1", "new") // 6, 7
	expect(t, f.log.Open("u1", 0, false), "u1", 6)
	expect(t, stranger, "new", 7)

	replay := f.log.Open("u1", 0, true)
	if _, _, _, err := replay.Next(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	replay.Commit() // 2 only: the owner's cursor must not move back from 5
	expect(t, f.log.Open("u1", 0, false), "u1", 6)
}

func TestLastEventIDFromBeforeRestartResyncs(t *testing.T) {
	f := newFeed()
	f.append("u1", "u1")
	c := f.log.Open("u1", 1000, true)
	out, recv, resync, err := c.Next(t.Context(), nil)
	if err != nil || !resync || len(recv) != 0 {
		t.Fatalf("resync=%v, recv=%v, err=%v", resync, recv, err)
	}
	if want := "id: 2\nevent: resync\ndata: {\"head\":2}\n\n"; string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
	c.Commit()
	f.append("u1")
	expect(t, c, "u1", 3)
}

func TestNextEndsWithItsContext(t *testing.T) {
	f := newFeed()
	c := f.log.Open("u1", 0, false)
	f.append("other")
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if out, _, _, err := c.Next(ctx, nil); err != context.DeadlineExceeded || len(out) != 0 {
		t.Fatalf("got %q, err=%v", out, err)
	}
}

func TestFireNoRepeatsAndGapsAreCountedAndDelivered(t *testing.T) {
	log := New(Config{})
	u1 := log.Owner("u1")
	c := log.Open("u1", 0, false)
	emit := func(shard int, fireNo uint64) {
		log.Append(&domain.FiringBatch{
			Shard:   shard,
			Metas:   []domain.FiringMeta{{FireNo: fireNo, Slot: 3, Owner: u1, Len: 2}},
			Payload: []byte(`{"`),
		}, emitNS)
	}
	for _, fireNo := range []uint64{1, 2, 2, 3, 5, 6} {
		emit(0, fireNo)
	}
	emit(1, 1)
	if log.Stats().FireNoErrors != 2 || log.Head() != 7 {
		t.Fatalf("violations %d, head %d, want 2 and 7", log.Stats().FireNoErrors, log.Head())
	}
	if _, recv, _, err := c.Next(t.Context(), make([]byte, 0, 4096)); err != nil || len(recv) != 7 {
		t.Fatalf("%d firings delivered, want 7, err=%v", len(recv), err)
	}
}

// stormBatch has one firing for each of n owners, one slot each.
func stormBatch(log *Log, n int) *domain.FiringBatch {
	b := &domain.FiringBatch{}
	p := `{"rule_id":"` + strings.Repeat("x", 240) + `"`
	for i := range n {
		b.Metas = append(b.Metas, domain.FiringMeta{
			Slot: uint32(i), Owner: log.Owner(fmt.Sprintf("u%d", i)),
			Off: uint32(len(b.Payload)), Len: uint32(len(p)),
		})
		b.Payload = append(b.Payload, p...)
	}
	return b
}

func fireAgain(b *domain.FiringBatch) {
	for i := range b.Metas {
		b.Metas[i].FireNo++
	}
}

func TestAppendAndNextDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	log := New(Config{ChunkBytes: 256 << 10, LogBytes: 4 << 20})
	b := stormBatch(log, 128)
	all, one := log.Open("", 0, false), log.Open("u7", 0, false)
	dst := make([]byte, 0, 64<<10)
	read := func(c ports.Cursor, frames int) {
		_, recv, _, err := c.Next(t.Context(), dst)
		if err != nil || len(recv) != frames {
			t.Fatalf("%d frames, want %d, err=%v", len(recv), frames, err)
		}
		c.Commit()
	}
	// One run is long enough to evict chunks.
	run := func() {
		for range 16 {
			fireAgain(b)
			log.Append(b, emitNS)
			read(all, 128)
			read(one, 1)
		}
	}
	for range 50 {
		run()
	}
	before := log.Stats().Evicted
	if n := testing.AllocsPerRun(100, run); n != 0 {
		t.Fatalf("%v allocations per run", n)
	}
	if evicted := log.Stats().Evicted - before; evicted < 100*1024 {
		t.Fatalf("only %d firings evicted", evicted)
	}
}

// Every eviction looks at all open cursors.
func BenchmarkAppend(b *testing.B) {
	const firings = 128
	for _, c := range []struct {
		name    string
		cursors int
		owner   string // prefix; those of stormBatch start with u
	}{{"cursors=0", 0, ""}, {"cursors=1000/silent", 1000, "silent"}, {"cursors=1000/reading", 1000, "u"}} {
		b.Run(c.name, func(b *testing.B) {
			log := New(Config{LogBytes: 64 << 20})
			batch := stormBatch(log, firings)
			var readers sync.WaitGroup
			for i := range c.cursors {
				cursor := log.Open(fmt.Sprintf("%s%d", c.owner, i%firings), 0, false)
				readers.Go(func() {
					ctx, cancel := context.WithCancel(b.Context()) // as every stream has its own
					defer cancel()
					dst := make([]byte, 0, 64<<10)
					for {
						if _, _, _, err := cursor.Next(ctx, dst); err != nil {
							return
						}
						cursor.Commit()
					}
				})
			}
			for log.Stats().Evicted == 0 { // the steady state: every chunk is a recycled one
				fireAgain(batch)
				log.Append(batch, emitNS)
			}
			for b.Loop() {
				fireAgain(batch)
				log.Append(batch, emitNS)
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*firings), "ns/firing")
			_ = log.Close()
			readers.Wait()
		})
	}
}
