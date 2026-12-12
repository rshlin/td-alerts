package main

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"syscall"

	"td-alerts/internal/flood"
)

// op is something that happens when the feed reaches tick at.
type op struct {
	at int
	do func(context.Context) error
}

// schedule hands over ops, which are sorted by at, as the feed reaches them. due has
// room for all of them, so that they never hold up the feed.
type schedule struct {
	ops []op
	due chan op
}

func newSchedule(ops []op) *schedule { return &schedule{ops: ops, due: make(chan op, len(ops))} }

func (s *schedule) reached(tick int, end bool) {
	for len(s.ops) > 0 && (end || s.ops[0].at <= tick) {
		s.due <- s.ops[0]
		s.ops = s.ops[1:]
	}
	if end {
		close(s.due)
	}
}

// work does what is due until everything is done.
func (s *schedule) work(ctx context.Context) error {
	for {
		select {
		case o, ok := <-s.due:
			if !ok {
				return nil
			}
			if err := o.do(ctx); err != nil {
				return err
			}
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// feed is the stream of one connection.
type feed struct {
	generator *flood.Generator
	ticks     int    // of all connections
	prepared  []byte // nil = generated while it is read
	at        int    // bytes of prepared that were read
	schedule  *schedule

	handedOver atomic.Int64 // position in the whole flood, for other goroutines
	maxLag     atomic.Int64 // ns
}

// newFeeds divides the flood between connections. The first one drives the schedule.
func newFeeds(cfg flood.Config, connections int, s *schedule) ([]*feed, error) {
	feeds := make([]*feed, connections)
	cfg.Parts = connections
	for i := range feeds {
		cfg.Part = i
		feeds[i] = &feed{generator: flood.New(cfg), ticks: cfg.Ticks}
	}
	feeds[0].schedule = s
	if cfg.Rate > 0 {
		return feeds, nil
	}
	// Without a rate, generating would be a large part of the work of a connection.
	errs := make([]error, connections)
	var wg sync.WaitGroup
	for i, f := range feeds {
		wg.Go(func() { errs[i] = f.prepare() })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return feeds, nil
}

// prepare keeps the messages outside the heap: a heap this large would make garbage
// collections rarer than they are in production.
func (f *feed) prepare() error {
	space, err := syscall.Mmap(-1, 0, (f.ticks+1)*flood.MaxMessage,
		syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return fmt.Errorf("prepare the feed: %w", err)
	}
	n, done := f.generator.Fill(space)
	if !done {
		return fmt.Errorf("prepare the feed: the messages do not fit into %d bytes", len(space))
	}
	f.prepared = space[:n]
	return nil
}

// fill implements inproc.Fill.
func (f *feed) fill(dst []byte) (n int, done bool) {
	var tick int
	if f.prepared == nil {
		n, done = f.generator.Fill(dst)
		tick = f.generator.Sent()
		f.maxLag.Store(int64(f.generator.MaxLag()))
	} else {
		n = copy(dst, f.prepared[f.at:])
		f.at += n
		done = f.at == len(f.prepared)
		tick = int(float64(f.at) / float64(max(len(f.prepared), 1)) * float64(f.ticks))
	}
	f.handedOver.Store(int64(tick))
	if f.schedule != nil {
		f.schedule.reached(tick, done)
	}
	return n, done
}
