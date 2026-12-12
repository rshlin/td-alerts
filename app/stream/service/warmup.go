package service

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"td-alerts/app/indicator"
	"td-alerts/app/stream/domain"
)

// History fetches the newest size bars of a live pair from /time_series at
// warm-up priority, oldest first, with the time the request went out (after any
// wait for credits). A symbol the API has no data for has no bars and no error.
type History interface {
	Bars(ctx context.Context, symbol, interval string, size int) (bars []indicator.Bar, sent time.Time, err error)
}

// WarmUpDeps are the optional collaborators of a WarmUp; the zero value works.
type WarmUpDeps struct {
	Now func() time.Time // [time.Now]
	Log *slog.Logger     // [slog.Default()]
}

// WarmUp is the worker that ends the warm-up of live pairs: for every pair that
// warms up and has had a tick since its gap it fetches the API's bars and merges
// them through the stream (Stream.Merge). A pair whose bar before the first local
// candle is not settled, or whose request failed, is asked again after
// WarmupRetry. At most WarmupConcurrency requests are in flight, first requests
// before retries; a pair no rule needs any more is dropped and its request
// cancelled.
type WarmUp struct {
	stream  *Stream
	history History
	retry   time.Duration
	slots   int
	now     func() time.Time
	log     *slog.Logger
}

// NewWarmUp builds the worker.
func NewWarmUp(cfg Config, stream *Stream, history History, deps WarmUpDeps) *WarmUp {
	def := DefaultConfig()
	if cfg.WarmupRetry <= 0 {
		cfg.WarmupRetry = def.WarmupRetry
	}
	if cfg.WarmupConcurrency < 1 {
		cfg.WarmupConcurrency = def.WarmupConcurrency
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	return &WarmUp{
		stream: stream, history: history, retry: cfg.WarmupRetry, slots: cfg.WarmupConcurrency,
		now: deps.Now, log: deps.Log.With("component", "stream-warmup"),
	}
}

// warmJob is the worker's view of one warming pair.
type warmJob struct {
	pair    WarmPair
	tried   bool      // a request was made for this warm-up
	next    time.Time // not before (retry)
	running bool
	cancel  context.CancelFunc
}

type warmDone struct {
	job *warmJob
	res MergeResult
	err error
}

// Run works until ctx is done; it waits for its requests before it returns nil.
func (w *WarmUp) Run(ctx context.Context) error {
	jobs := map[pairKey]*warmJob{}
	done := make(chan warmDone)
	var wg sync.WaitGroup
	defer wg.Wait()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	running := 0
	for {
		next := w.sync(jobs)
		for _, j := range w.due(jobs) {
			if running >= w.slots {
				break
			}
			running++
			w.start(ctx, &wg, j, done)
		}
		timer.Reset(time.Hour)
		if !next.IsZero() {
			timer.Reset(max(next.Sub(w.now()), time.Millisecond))
		}
		select {
		case <-ctx.Done():
			for _, j := range jobs {
				if j.cancel != nil {
					j.cancel()
				}
			}
			return nil
		case <-w.stream.engine.WarmUps():
		case <-timer.C:
		case d := <-done:
			running--
			w.finish(jobs, d)
		}
	}
}

// sync brings the jobs in line with the engine's warming pairs and returns the
// earliest retry time of a ready pair that waits (zero for none).
func (w *WarmUp) sync(jobs map[pairKey]*warmJob) time.Time {
	pairs := w.stream.engine.Warming()
	seen := make(map[pairKey]bool, len(pairs))
	var next time.Time
	for _, p := range pairs {
		k := pairKey{p.Symbol, p.Interval}
		seen[k] = true
		j, ok := jobs[k]
		if !ok || j.pair.Gen != p.Gen {
			if ok && j.cancel != nil {
				j.cancel()
			}
			j = &warmJob{}
			jobs[k] = j
		}
		j.pair = p
		if p.Ready && !j.running && !j.next.IsZero() && (next.IsZero() || j.next.Before(next)) {
			next = j.next
		}
	}
	for k, j := range jobs {
		if !seen[k] {
			if j.cancel != nil {
				j.cancel()
			}
			delete(jobs, k)
		}
	}
	return next
}

// due lists the ready pairs that may be asked now: first requests first, then
// retries by their time, each in pair order.
func (w *WarmUp) due(jobs map[pairKey]*warmJob) []*warmJob {
	now := w.now()
	var out []*warmJob
	for _, j := range jobs {
		if j.pair.Ready && !j.running && !j.next.After(now) {
			out = append(out, j)
		}
	}
	slices.SortFunc(out, func(a, b *warmJob) int {
		if a.tried != b.tried {
			if !a.tried {
				return -1
			}
			return 1
		}
		if c := a.next.Compare(b.next); c != 0 {
			return c
		}
		if c := strings.Compare(a.pair.Symbol, b.pair.Symbol); c != 0 {
			return c
		}
		ia, _ := domain.ParseInterval(a.pair.Interval)
		ib, _ := domain.ParseInterval(b.pair.Interval)
		return int(ia.Dur - ib.Dur)
	})
	return out
}

func (w *WarmUp) start(ctx context.Context, wg *sync.WaitGroup, j *warmJob, done chan<- warmDone) {
	jctx, cancel := context.WithCancel(ctx)
	j.running, j.tried, j.cancel = true, true, cancel
	p := j.pair
	wg.Go(func() {
		defer cancel()
		d := warmDone{job: j}
		var bars []indicator.Bar
		var sent time.Time
		bars, sent, d.err = w.history.Bars(jctx, p.Symbol, p.Interval, p.Size)
		if d.err == nil {
			d.res, d.err = w.stream.Merge(jctx, p, bars, sent)
		}
		select {
		case done <- d:
		case <-ctx.Done():
		}
	})
}

func (w *WarmUp) finish(jobs map[pairKey]*warmJob, d warmDone) {
	j := d.job
	j.running, j.cancel = false, nil
	k := pairKey{j.pair.Symbol, j.pair.Interval}
	if jobs[k] != j {
		return // dropped or superseded by a newer warm-up meanwhile
	}
	p := j.pair
	switch {
	case d.err != nil:
		j.next = w.now().Add(w.retry)
		w.log.Warn("warm-up request failed", "symbol", p.Symbol, "interval", p.Interval, "retry_in", w.retry, "err", d.err)
	case d.res == MergeRetry:
		j.next = w.now().Add(w.retry)
		w.log.Debug("warm-up waits for the API to publish a bar", "symbol", p.Symbol, "interval", p.Interval)
	case d.res == MergeWait:
		j.next = time.Time{}
	default:
		delete(jobs, k)
		if d.res == MergeDone {
			w.log.Info("pair warmed up", "symbol", p.Symbol, "interval", p.Interval)
		}
	}
}
