// Package worker runs the news rules: it polls each symbol that has news rules at an interval, with
// one list request per symbol shared by all its rules, and at once when a rule is created. With
// several instances it polls only the symbols this instance owns, and a symbol it gains at once.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	clusterdomain "td-alerts/app/cluster/domain"
	cluster "td-alerts/app/cluster/service"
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

// Ownership tells which symbols this instance polls; app/cluster implements it.
type Ownership interface {
	// Owns reports whether this instance holds symbol.
	Owns(symbol string) bool
	// Changes delivers the symbols this instance gains and loses.
	Changes() <-chan cluster.Change
}

// Option configures the worker.
type Option func(*Worker)

// WithOwnership makes the worker poll only the symbols o owns and poll a gained symbol at once.
// Without it the worker owns every symbol (a single instance).
func WithOwnership(o Ownership) Option { return func(w *Worker) { w.own = o } }

// Worker schedules the news steps.
type Worker struct {
	checker Checker
	cfg     Config
	now     func() time.Time
	log     *slog.Logger
	wake    chan struct{}
	own     Ownership
}

// New returns the worker; now is the clock the due times are read against.
func New(checker Checker, cfg Config, now func() time.Time, log *slog.Logger, opts ...Option) *Worker {
	w := &Worker{checker: checker, cfg: cfg, now: now, log: log, wake: make(chan struct{}, 1)}
	for _, o := range opts {
		o(w)
	}
	return w
}

// owned keeps the rules of the symbols this instance owns.
func (w *Worker) owned(rules map[string][]domain.Rule) map[string][]domain.Rule {
	if w.own == nil || rules == nil {
		return rules
	}
	maps.DeleteFunc(rules, func(sym string, _ []domain.Rule) bool { return !w.own.Owns(sym) })
	return rules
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
	var changes <-chan cluster.Change // nil without ownership: never ready
	if w.own != nil {
		changes = w.own.Changes()
	}
	var gained []string       // symbols gained since the last reload: polled at once
	var lost []cluster.Change // changes whose lost symbols still have a step in flight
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
			rules = w.owned(rules)
			if rules == nil && err != nil {
				reloadAt = now.Add(w.cfg.RetryAfter)
			} else {
				update(entries, rules)
				for _, sym := range gained {
					touch(entries, sym)
				}
				gained = nil
			}
		}
		lost = settle(entries, lost)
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
			for _, c := range lost {
				c.Done()
			}
			return nil
		case <-w.wake:
			reload = true
		case ch, ok := <-changes:
			if !ok { // the cluster service has left
				changes = nil
				continue
			}
			// The reload drops a lost symbol and adds a gained one, which is then polled at once.
			// A lost symbol's lease is released (Done) once its step in flight has committed.
			reload = true
			gained = append(gained, ch.Gained...)
			lost = append(lost, ch)
		case r := <-results:
			running--
			next := w.now().Add(w.cfg.Interval)
			var fenced clusterdomain.ErrFenced
			if errors.As(r.err, &fenced) {
				// Another instance holds the symbol now: nothing was written; reload to drop it.
				w.log.InfoContext(ctx, "news step fenced; symbol moved", "symbol", r.symbol)
				reload = true
				next = w.now().Add(w.cfg.RetryAfter)
			} else if r.err != nil {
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

// settle reports done every change none of whose lost symbols has a step in flight, and returns the
// others.
func settle(entries map[string]*entry, changes []cluster.Change) []cluster.Change {
	var keep []cluster.Change
	for _, c := range changes {
		if slices.ContainsFunc(c.Lost, func(sym string) bool { e, ok := entries[sym]; return ok && e.running }) {
			keep = append(keep, c)
			continue
		}
		c.Done()
	}
	return keep
}

// touch makes sym due at once, or polled again right after its running step.
func touch(entries map[string]*entry, sym string) {
	switch e, ok := entries[sym]; {
	case !ok:
	case e.running:
		e.again = true
	default:
		e.due = time.Time{}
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
