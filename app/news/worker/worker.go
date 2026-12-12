// Package worker runs the news rules: it polls each symbol that has news rules at an interval, with
// one list request per symbol shared by all its rules, and at once when a rule is created.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"td-alerts/app/news/domain"
)

// Checker is the news service's check.
type Checker interface {
	// Rules returns the news rules by symbol; with an error it may still return the rules it read.
	Rules(ctx context.Context) (map[string][]domain.Rule, error)
	// Check runs one news step over the rules of symbol.
	Check(ctx context.Context, symbol string, rules []domain.Rule) error
}

// Config is the worker's configuration; app/cli reads it from NEWS_* variables.
type Config struct {
	// Interval is how often each symbol's press releases are polled.
	Interval time.Duration `env:"POLL_INTERVAL" envDefault:"5m"`
	// RetryAfter is when a symbol is polled again after a failed step.
	RetryAfter time.Duration `env:"RETRY_AFTER" envDefault:"1m"`
	// Concurrency is how many symbols are polled at once. News waits for credits at the lowest
	// priority, so a small number keeps the limiter's queue short.
	Concurrency int `env:"CONCURRENCY" envDefault:"2"`
}

// DefaultConfig is the configuration of an environment without overrides.
func DefaultConfig() Config {
	return Config{Interval: 5 * time.Minute, RetryAfter: time.Minute, Concurrency: 2}
}

// Validate returns every problem of the configuration.
func (c Config) Validate() error {
	var errs []error
	if c.Interval <= 0 {
		errs = append(errs, errors.New("NEWS_POLL_INTERVAL must be positive"))
	}
	if c.RetryAfter <= 0 {
		errs = append(errs, errors.New("NEWS_RETRY_AFTER must be positive"))
	}
	if c.Concurrency < 1 {
		errs = append(errs, fmt.Errorf("NEWS_CONCURRENCY is %d, want at least 1", c.Concurrency))
	}
	return errors.Join(errs...)
}

// Worker schedules the news steps.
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

// Wake makes the worker reload the rules: a symbol with a rule it has not checked yet is polled at
// once, and symbols without rules are dropped. It never blocks.
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// entry is one symbol with news rules.
type entry struct {
	rules   []domain.Rule
	due     time.Time // zero: at once
	running bool
	again   bool // a new rule came during the step: poll again at once
	gone    bool // its last rule went during the step: drop it afterwards
}

type result struct {
	symbol string
	err    error
}

// Run polls symbols as they come due until ctx is done; then it waits for the steps in flight.
func (w *Worker) Run(ctx context.Context) error {
	entries := map[string]*entry{}
	results := make(chan result)
	running := 0
	reload := true
	var reloadAt time.Time
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		now := w.now()
		if reload || !reloadAt.IsZero() && !now.Before(reloadAt) {
			reload, reloadAt = false, time.Time{}
			rules, err := w.checker.Rules(ctx)
			if err != nil && ctx.Err() == nil {
				w.log.ErrorContext(ctx, "news rules", "err", err)
			}
			if rules == nil && err != nil {
				reloadAt = now.Add(w.cfg.RetryAfter)
			} else {
				update(entries, rules)
			}
		}
		// Start the due symbols, the longest due first.
		var due []string
		for sym, e := range entries {
			if !e.running && !e.due.After(now) {
				due = append(due, sym)
			}
		}
		slices.SortFunc(due, func(a, b string) int { return entries[a].due.Compare(entries[b].due) })
		for _, sym := range due {
			if running >= w.cfg.Concurrency {
				break
			}
			e := entries[sym]
			e.running = true
			running++
			go func(sym string, rules []domain.Rule) {
				results <- result{symbol: sym, err: w.checker.Check(ctx, sym, rules)}
			}(sym, e.rules)
		}

		var wakeAt time.Time
		for _, e := range entries {
			if !e.running && (wakeAt.IsZero() || e.due.Before(wakeAt)) {
				wakeAt = e.due
			}
		}
		if !reloadAt.IsZero() && (wakeAt.IsZero() || reloadAt.Before(wakeAt)) {
			wakeAt = reloadAt
		}
		timer.Stop()
		var timeout <-chan time.Time
		// While every slot is busy, a due symbol waits for a result rather than the timer.
		if !wakeAt.IsZero() && (running < w.cfg.Concurrency || wakeAt.After(now)) {
			timer.Reset(max(0, wakeAt.Sub(now)))
			timeout = timer.C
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
			next := w.now().Add(w.cfg.Interval)
			if r.err != nil {
				if ctx.Err() == nil {
					w.log.WarnContext(ctx, "news step failed; retrying later", "symbol", r.symbol, "err", r.err, "retry_after", w.cfg.RetryAfter)
				}
				next = w.now().Add(w.cfg.RetryAfter)
			}
			e := entries[r.symbol]
			if e.gone {
				delete(entries, r.symbol)
				continue
			}
			e.running, e.due = false, next
			if e.again {
				e.again, e.due = false, time.Time{}
			}
		case <-timeout:
		}
	}
}

// update takes the current rules: symbols without rules are dropped, and a symbol with a rule that
// was not there before is due at once.
func update(entries map[string]*entry, rules map[string][]domain.Rule) {
	for sym, e := range entries {
		if _, ok := rules[sym]; ok {
			continue
		}
		if e.running {
			// Kept until its step ends, so that a rule added back meanwhile never runs a second step
			// on the symbol at the same time.
			e.gone, e.again = true, false
		} else {
			delete(entries, sym)
		}
	}
	for sym, rs := range rules {
		e, ok := entries[sym]
		if !ok {
			entries[sym] = &entry{rules: rs}
			continue
		}
		if e.gone || hasNewRule(e.rules, rs) {
			if e.running {
				e.again = true
			} else {
				e.due = time.Time{}
			}
		}
		e.rules, e.gone = rs, false
	}
}

func hasNewRule(old, cur []domain.Rule) bool {
	for _, r := range cur {
		if !slices.ContainsFunc(old, func(o domain.Rule) bool { return o.ID == r.ID }) {
			return true
		}
	}
	return false
}
