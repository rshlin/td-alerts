// Package worker runs the live daily rules: it checks each symbol's rules when a new closed daily
// candle can have come, that is when the symbol's cached daily data expires, and at once when a rule
// is created.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"td-alerts/app/daily/service"
)

// Checker is the daily service's live check.
type Checker interface {
	// Rules returns the daily rules by symbol; with an error it may still return the rules it read.
	Rules(ctx context.Context) (map[string][]service.LiveRule, error)
	// Check checks the rules of symbol and returns when its data can next change (zero: unknown).
	Check(ctx context.Context, symbol string, rules []service.LiveRule) (time.Time, error)
}

// Config is the worker's configuration; app/cli reads it from DAILY_* variables.
type Config struct {
	// Concurrency is how many symbols are checked at once. Each check waits for its credits at the
	// daily priority, so a small number spreads the work instead of queueing a burst.
	Concurrency int `env:"CONCURRENCY" envDefault:"4"`
	// RetryAfter is when a symbol is checked again after a failed check, or when its data has no
	// known expiry (nothing cached, or no data for the symbol).
	RetryAfter time.Duration `env:"RETRY_AFTER" envDefault:"2m"`
}

// DefaultConfig is the configuration of an environment without overrides.
func DefaultConfig() Config { return Config{Concurrency: 4, RetryAfter: 2 * time.Minute} }

// Validate returns every problem of the configuration.
func (c Config) Validate() error {
	var errs []error
	if c.Concurrency < 1 {
		errs = append(errs, fmt.Errorf("DAILY_CONCURRENCY is %d, want at least 1", c.Concurrency))
	}
	if c.RetryAfter <= 0 {
		errs = append(errs, errors.New("DAILY_RETRY_AFTER must be positive"))
	}
	return errors.Join(errs...)
}

// Worker schedules the live daily checks.
type Worker struct {
	checker Checker
	cfg     Config
	now     func() time.Time
	log     *slog.Logger
	wake    chan struct{}
}

// New returns the worker; now is the clock the due times are read against.
func New(checker Checker, cfg Config, now func() time.Time, log *slog.Logger) *Worker {
	return &Worker{checker: checker, cfg: cfg, now: now, log: log, wake: make(chan struct{}, 1)}
}

// Wake makes the worker reload the daily rules: a symbol with a rule it has not checked yet is
// checked at once, and symbols without rules are dropped. It never blocks.
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

type result struct {
	symbol string
	next   time.Time
	err    error
}

// Run checks symbols as they come due until ctx is done; then it waits for the checks in flight.
func (w *Worker) Run(ctx context.Context) error {
	s := newSchedule()
	results := make(chan result)
	running := 0
	reload, loaded := true, false
	var reloadAt time.Time // when a failed reload is retried
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		now := w.now()
		if reload || !reloadAt.IsZero() && !now.Before(reloadAt) {
			reload, reloadAt = false, time.Time{}
			rules, err := w.checker.Rules(ctx)
			if err != nil && ctx.Err() == nil {
				w.log.ErrorContext(ctx, "daily rules", "err", err)
			}
			if rules == nil && err != nil {
				reloadAt = now.Add(w.cfg.RetryAfter)
			} else {
				// The first load is the backlog of every symbol; later ones bring new rules, which go first.
				s.update(rules, loaded)
				loaded = true
			}
			s.promote(now)
		}
		for running < w.cfg.Concurrency {
			symbol, rules, ok := s.pop()
			if !ok {
				break
			}
			running++
			go func() {
				next, err := w.checker.Check(ctx, symbol, rules)
				results <- result{symbol: symbol, next: next, err: err}
			}()
		}

		wakeAt := s.earliest
		if !reloadAt.IsZero() && (wakeAt.IsZero() || reloadAt.Before(wakeAt)) {
			wakeAt = reloadAt
		}
		timer.Stop()
		var due <-chan time.Time
		if !wakeAt.IsZero() {
			timer.Reset(max(0, wakeAt.Sub(now)))
			due = timer.C
		}
		select {
		case <-ctx.Done():
			for ; running > 0; running-- {
				<-results
			}
			return nil
		case <-w.wake:
			reload = true
		case r := <-results:
			running--
			if r.err != nil && ctx.Err() == nil {
				w.log.WarnContext(ctx, "daily check failed; retrying later", "symbol", r.symbol, "err", r.err, "retry_after", w.cfg.RetryAfter)
			}
			now := w.now()
			next := r.next
			if r.err != nil || !next.After(now) {
				next = now.Add(w.cfg.RetryAfter)
			}
			s.done(r.symbol, next)
		case <-due:
			s.promote(w.now())
		}
	}
}

// entry is one symbol with daily rules.
type entry struct {
	rules   []service.LiveRule
	due     time.Time // when to check it next, while idle
	queued  bool
	seq     int  // the queue item that is current; older items are stale
	running bool // a check is in flight
	again   bool // a new rule came during the check: check again at once
	gone    bool // its last rule went during the check: drop it afterwards
}

type item struct {
	symbol string
	seq    int
}

// schedule orders the checks: symbols with a new rule first (urgent), then due symbols oldest due
// first. Idle symbols wait for their due time; earliest is the soonest of those (zero: none).
type schedule struct {
	entries  map[string]*entry
	urgent   []item
	ready    []item
	earliest time.Time
}

func newSchedule() *schedule { return &schedule{entries: map[string]*entry{}} }

// update takes the current rules: symbols without rules are dropped, and a symbol with a rule that
// was not there before is queued at once (a new rule is checked on the latest closed candle), ahead
// of the due symbols when urgent.
func (s *schedule) update(rules map[string][]service.LiveRule, urgent bool) {
	for sym, e := range s.entries {
		if _, ok := rules[sym]; ok {
			continue
		}
		if e.running {
			e.gone, e.again = true, false
		} else {
			delete(s.entries, sym) // its queue items are stale now
		}
	}
	for sym, rs := range rules {
		e, ok := s.entries[sym]
		if !ok {
			e = &entry{}
			s.entries[sym] = e
		}
		fresh := !ok || hasNewRule(e.rules, rs)
		e.rules, e.gone = rs, false
		switch {
		case !fresh:
		case e.running:
			e.again = true
		default:
			s.enqueue(sym, e, urgent)
		}
	}
}

func hasNewRule(old, cur []service.LiveRule) bool {
	for _, r := range cur {
		if !slices.ContainsFunc(old, func(o service.LiveRule) bool { return o.ID == r.ID }) {
			return true
		}
	}
	return false
}

func (s *schedule) enqueue(sym string, e *entry, urgent bool) {
	e.queued = true
	e.seq++
	it := item{symbol: sym, seq: e.seq}
	if urgent {
		s.urgent = append(s.urgent, it)
	} else {
		s.ready = append(s.ready, it)
	}
}

// promote queues every idle symbol that is due by now, oldest due first, and finds the next due time.
func (s *schedule) promote(now time.Time) {
	var due []string
	s.earliest = time.Time{}
	for sym, e := range s.entries {
		switch {
		case e.queued || e.running:
		case !e.due.After(now):
			due = append(due, sym)
		case s.earliest.IsZero() || e.due.Before(s.earliest):
			s.earliest = e.due
		}
	}
	slices.SortFunc(due, func(a, b string) int { return s.entries[a].due.Compare(s.entries[b].due) })
	for _, sym := range due {
		s.enqueue(sym, s.entries[sym], false)
	}
}

// pop takes the next symbol to check and marks it running.
func (s *schedule) pop() (string, []service.LiveRule, bool) {
	for _, q := range []*[]item{&s.urgent, &s.ready} {
		for len(*q) > 0 {
			it := (*q)[0]
			*q = (*q)[1:]
			e, ok := s.entries[it.symbol]
			if !ok || !e.queued || e.seq != it.seq {
				continue
			}
			e.queued, e.running = false, true
			return it.symbol, e.rules, true
		}
	}
	return "", nil, false
}

// done records a finished check: the symbol is due again at next, or at once if a rule came meanwhile.
func (s *schedule) done(sym string, next time.Time) {
	e, ok := s.entries[sym]
	if !ok {
		return
	}
	e.running = false
	if e.gone {
		delete(s.entries, sym)
		return
	}
	e.due = next
	if e.again {
		e.again = false
		s.enqueue(sym, e, true)
		return
	}
	if s.earliest.IsZero() || next.Before(s.earliest) {
		s.earliest = next
	}
}
