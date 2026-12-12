package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"td-alerts/app/indicator"
	rules "td-alerts/app/rules/domain"
	"td-alerts/app/stream/domain"
)

// Stream applies ticks to the engine and commits every Step before the caller
// goes on, so that the disk always holds a prefix of what the engine did.
//
// One lock covers Apply (or Forget) and its commit, so Steps reach the store in
// the order the engine made them. Eval ticks, alerts, rule state changes,
// evictions and forgotten symbols are committed at once. A live Step with none
// of these (only last ticks and candles) waits for the next flush, at most
// FlushInterval later, merged with the others; any later commit writes it first.
//
// A failed commit leaves memory ahead of the disk: Stream calls fatal, which in
// production logs and exits, and refuses every later call with the same error.
type Stream struct {
	engine   *Engine
	store    Store
	interval time.Duration
	fatal    func(error)
	metrics  Metrics

	mu      sync.Mutex
	err     error
	pending pending
}

// NewStream returns a stream over a restored engine. fatal is called once, with
// the error, when a commit fails.
func NewStream(cfg Config, engine *Engine, store Store, fatal func(error)) *Stream {
	return &Stream{engine: engine, store: store, interval: cfg.FlushInterval, fatal: fatal, pending: newPending()}
}

// Metrics records the alert latency. app/platform/metrics implements it.
type Metrics interface{ AlertLatency(d time.Duration) }

// WithMetrics makes the stream record, for every alert it commits, the time from the arrival of the
// tick that fired it to the alert's detected_at. Call it before the stream is used.
func (s *Stream) WithMetrics(m Metrics) *Stream {
	s.metrics = m
	return s
}

// observe records the latency of the alerts of a committed step. An alert is matched to the last tick
// of its symbol in the batch; one without a tick (a merge) has no arrival time and is skipped.
func (s *Stream) observe(ticks []domain.Tick, step domain.Step) {
	if s.metrics == nil || len(step.Alerts) == 0 {
		return
	}
	arrived := make(map[string]time.Time, len(ticks))
	for _, t := range ticks {
		arrived[t.Symbol] = t.ReceivedAt
	}
	for _, a := range step.Alerts {
		if at, ok := arrived[a.Symbol]; ok && !at.IsZero() {
			if d := a.DetectedAt.Sub(at); d >= 0 {
				s.metrics.AlertLatency(d)
			}
		}
	}
}

// Ingest applies a batch of eval ticks and commits the Step before it returns,
// so the alerts are readable once it does. It is all or nothing: an *OrderError
// (apperr.Invalid) applies nothing. accepted is len(ticks) on success.
func (s *Stream) Ingest(ctx context.Context, ticks []domain.Tick) (accepted int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return 0, s.err
	}
	step, err := s.apply(ctx, ticks)
	if err != nil {
		return 0, err
	}
	if err := s.commitNow(ctx, step); err != nil {
		return 0, err
	}
	s.observe(ticks, step)
	return len(ticks), nil
}

// OnTick applies one live tick. A Step with a transition is committed before it
// returns; one with only the last tick and candles (or a correction's candles)
// is left for the flush. A live tick is never out of order: one with an older
// minute is a correction (see Engine.Apply), so the caller passes every tick
// without filtering by timestamp. It returns ctx.Err() without applying when
// ctx is done.
func (s *Stream) OnTick(ctx context.Context, tick domain.Tick) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	step, err := s.apply(ctx, []domain.Tick{tick})
	if err != nil {
		return err
	}
	if deferrable(step) {
		s.pending.add(step)
		return nil
	}
	if err := s.commitNow(ctx, step); err != nil {
		return err
	}
	s.observe([]domain.Tick{tick}, step)
	return nil
}

// Forget erases the previous tick of symbols (live unsubscribe) in memory and on
// disk before it returns.
func (s *Stream) Forget(ctx context.Context, symbols []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	return s.commitNow(ctx, s.engine.Forget(symbols))
}

// Change creates or deletes a rule through the engine (persist runs under the
// engine lock, see Engine.Change), then commits the symbols the change evicted,
// so the disk does not keep an idle symbol the engine dropped. It implements
// the rules service Engine port.
func (s *Stream) Change(ctx context.Context, change rules.Change, persist func(context.Context) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	// The row may be written by now: a client that goes away must not fail it.
	if err := s.engine.Change(context.WithoutCancel(ctx), change, persist); err != nil {
		return err
	}
	return s.commitNow(ctx, s.engine.Forget(nil))
}

// Merge ends a warm-up with the API's bars (see Engine.Merge) and commits the
// rewritten series before it returns.
func (s *Stream) Merge(ctx context.Context, p WarmPair, bars []indicator.Bar, sent time.Time) (MergeResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return 0, s.err
	}
	res, step := s.engine.Merge(p, bars, sent)
	if res != MergeDone {
		return res, nil
	}
	return res, s.commitNow(ctx, step)
}

// Resume tells the engine the feed subscribed the symbols again, so a gap
// since their last tick warms up the pairs it crossed (see Engine.Resume). Call
// it in order with the ticks.
func (s *Stream) Resume(symbols []string) { s.engine.Resume(symbols) }

// Flush commits the pending live Steps, if any.
func (s *Stream) Flush(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	return s.flush(ctx)
}

// Run flushes every FlushInterval until ctx is done, then flushes once more so a
// graceful stop loses nothing. It returns the error of a failed commit.
func (s *Stream) Run(ctx context.Context) error {
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return s.Flush(context.WithoutCancel(ctx))
		case <-t.C:
			if err := s.Flush(ctx); err != nil {
				return err
			}
		}
	}
}

// apply runs the engine. An order error changed nothing and is returned as is;
// any other error broke the engine halfway, so it is fatal like a failed commit.
func (s *Stream) apply(ctx context.Context, ticks []domain.Tick) (domain.Step, error) {
	step, err := s.engine.Apply(ctx, ticks)
	if err == nil {
		return step, nil
	}
	if _, ok := errors.AsType[*OrderError](err); ok {
		return domain.Step{}, err
	}
	s.fail(fmt.Errorf("stream engine failed, memory is ahead of the disk: %w", err))
	return domain.Step{}, s.err
}

// commitNow writes the pending Steps, then step. Each commit is one transaction,
// so a crash between them still leaves a prefix.
func (s *Stream) commitNow(ctx context.Context, step domain.Step) error {
	if err := s.flush(ctx); err != nil {
		return err
	}
	return s.commit(ctx, step)
}

func (s *Stream) flush(ctx context.Context) error {
	if s.pending.empty() {
		return nil
	}
	step := s.pending.step
	s.pending = newPending()
	return s.commit(ctx, step)
}

func (s *Stream) commit(ctx context.Context, step domain.Step) error {
	if empty(step) {
		return nil
	}
	if err := s.store.Commit(context.WithoutCancel(ctx), step); err != nil {
		s.fail(fmt.Errorf("stream commit failed, memory is ahead of the disk: %w", err))
		return s.err
	}
	return nil
}

// fail records err, refusing every later call, and reports it to fatal.
func (s *Stream) fail(err error) {
	s.err = err
	s.fatal(err)
}

// deferrable reports whether step holds only last ticks and candles of live
// symbols, which may wait for the next flush.
func deferrable(step domain.Step) bool {
	if len(step.Alerts) > 0 || len(step.RuleStates) > 0 || len(step.Evict) > 0 || len(step.Rewrite) > 0 || len(step.Forget) > 0 {
		return false
	}
	for _, st := range step.Symbols {
		if strings.HasPrefix(st.Symbol, EvalPrefix) {
			return false
		}
	}
	return true
}

func empty(step domain.Step) bool {
	return len(step.Evict) == 0 && len(step.Rewrite) == 0 && len(step.Alerts) == 0 && len(step.RuleStates) == 0 &&
		len(step.Symbols) == 0 && len(step.Bars) == 0 && len(step.Forget) == 0
}

// pending merges deferrable Steps: the newest last tick per symbol and the
// newest version of each candle (upserted by start in the store anyway).
type pending struct {
	step domain.Step
	syms map[string]int
	bars map[barKey]int
}

type barKey struct {
	symbol, interval string
	start            time.Time
}

func newPending() pending {
	return pending{syms: map[string]int{}, bars: map[barKey]int{}}
}

func (p *pending) empty() bool { return empty(p.step) }

func (p *pending) add(step domain.Step) {
	for _, st := range step.Symbols {
		if i, ok := p.syms[st.Symbol]; ok {
			p.step.Symbols[i] = st
			continue
		}
		p.syms[st.Symbol] = len(p.step.Symbols)
		p.step.Symbols = append(p.step.Symbols, st)
	}
	for _, c := range step.Bars {
		k := barKey{c.Symbol, c.Interval, c.Bar.Start.UTC()}
		if i, ok := p.bars[k]; ok {
			p.step.Bars[i] = c
			continue
		}
		p.bars[k] = len(p.step.Bars)
		p.step.Bars = append(p.step.Bars, c)
	}
}
