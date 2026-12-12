// Package service is the market data service: it spends the account's credits fairly, coalesces
// identical calls, retries transient failures and remembers what the API has no data for.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"td-alerts/app/marketdata/domain"
)

// Fetcher makes one call to the API. The HTTP client in app/marketdata/client implements it.
type Fetcher interface {
	Fetch(ctx context.Context, req domain.Request) (domain.Response, error)
}

// Metrics records spent credits. app/platform/metrics implements it.
type Metrics interface{ CreditsSpent(n int) }

// Config configures the service. Every field comes from the environment (see the env tags) and has a
// default; nothing in the service assumes a particular budget.
type Config struct {
	// CreditsPerMinute is the account's budget per calendar minute.
	CreditsPerMinute int `env:"CREDITS_PER_MINUTE" envDefault:"610"`
	// BackgroundReserve is the part of the budget, from 0 up to but excluding 1, that daily and news
	// requests leave to backtest and warm-up.
	BackgroundReserve float64 `env:"BACKGROUND_RESERVE" envDefault:"0.1"`
	// Costs is the price of an endpoint in credits; an endpoint that is not listed costs 1.
	Costs map[string]int
	// MaxAttempts bounds the tries of one call that fails on the network or with a 5xx.
	MaxAttempts int `env:"MAX_ATTEMPTS" envDefault:"4"`
	// BackoffBase is the first pause between tries; it doubles up to BackoffMax.
	BackoffBase time.Duration `env:"BACKOFF_BASE" envDefault:"500ms"`
	BackoffMax  time.Duration `env:"BACKOFF_MAX" envDefault:"8s"`
	// NoDataTTL is how long "the API has no data" or "invalid request" is remembered.
	NoDataTTL time.Duration `env:"NO_DATA_TTL" envDefault:"24h"`
}

// DefaultConfig is the configuration of an environment without overrides.
func DefaultConfig() Config {
	return Config{
		CreditsPerMinute:  610,
		BackgroundReserve: 0.1,
		MaxAttempts:       4,
		BackoffBase:       500 * time.Millisecond,
		BackoffMax:        8 * time.Second,
		NoDataTTL:         24 * time.Hour,
	}
}

// Validate returns every problem of the configuration.
func (c Config) Validate() error {
	var errs []error
	if c.CreditsPerMinute < 1 {
		errs = append(errs, errors.New("TWELVEDATA_CREDITS_PER_MINUTE must be at least 1"))
	}
	if c.BackgroundReserve < 0 || c.BackgroundReserve >= 1 {
		errs = append(errs, errors.New("TWELVEDATA_BACKGROUND_RESERVE must be in [0, 1)"))
	}
	for name, cost := range c.Costs {
		if cost < 1 || cost > c.CreditsPerMinute {
			errs = append(errs, fmt.Errorf("cost of %q is %d, want 1..%d", name, cost, c.CreditsPerMinute))
		}
	}
	if c.MaxAttempts < 1 {
		errs = append(errs, errors.New("TWELVEDATA_MAX_ATTEMPTS must be at least 1"))
	}
	if c.BackoffBase < 0 || c.BackoffMax < c.BackoffBase {
		errs = append(errs, errors.New("backoff must satisfy 0 <= base <= max"))
	}
	if c.NoDataTTL < 0 {
		errs = append(errs, errors.New("TWELVEDATA_NO_DATA_TTL is negative"))
	}
	return errors.Join(errs...)
}

// Reserve is the number of credits the background priorities leave to the foreground.
func (c Config) Reserve() int { return int(float64(c.CreditsPerMinute) * c.BackgroundReserve) }

// Options are the collaborators of a Service. Zero values mean the real clock, real sleeps and no metrics.
type Options struct {
	Clock   *Clock
	Sleep   func(ctx context.Context, d time.Duration) error
	Metrics Metrics
	Logger  *slog.Logger
}

// Service is the entry to Twelve Data for the rest of the engine.
type Service struct {
	cfg     Config
	fetch   Fetcher
	limiter *Limiter
	now     func() time.Time
	sleep   func(ctx context.Context, d time.Duration) error
	metrics Metrics
	log     *slog.Logger

	mu      sync.Mutex
	flights map[string]*flight
	noData  map[string]noDataEntry
}

type noDataEntry struct {
	until time.Time
	err   *domain.Error
}

// maxRateLimited is how many 429 answers in a row a call survives before it gives up.
const maxRateLimited = 3

// maxNoData caps the "no data" memory, since symbols come from users.
const maxNoData = 10000

// New builds a Service.
func New(cfg Config, fetch Fetcher, opts Options) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	clock := RealClock()
	if opts.Clock != nil {
		clock = *opts.Clock
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = realSleep
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		cfg:     cfg,
		fetch:   fetch,
		limiter: NewLimiter(cfg.CreditsPerMinute, cfg.Reserve(), clock),
		now:     clock.Now,
		sleep:   sleep,
		metrics: opts.Metrics,
		log:     logger,
		flights: map[string]*flight{},
		noData:  map[string]noDataEntry{},
	}, nil
}

// Waiters is the number of callers waiting on the in-flight call of the request, 0 if none.
func (s *Service) Waiters(req domain.Request) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.flights[req.Key()]; ok {
		return f.waiters
	}
	return 0
}

// Limiter exposes the credit limiter, for tests and metrics.
func (s *Service) Limiter() *Limiter { return s.limiter }

// Get makes the call, or joins an identical call that is already in flight. The error is a
// *domain.Error, or the context's error when ctx ends first. A call that nobody waits for any more is
// cancelled; it spends no credits if it was still waiting for them.
//
// A caller that joins with a higher priority raises the shared call, if it is still waiting for credits;
// a call that has already been granted its credits and is on the wire cannot go faster.
func (s *Service) Get(ctx context.Context, req domain.Request) (domain.Response, error) {
	key := req.Key()
	if err := s.fits(req); err != nil {
		return domain.Response{}, err
	}
	s.mu.Lock()
	if e, ok := s.noData[key]; ok {
		if s.now().Before(e.until) {
			s.mu.Unlock()
			return domain.Response{}, e.err
		}
		delete(s.noData, key)
	}
	f, ok := s.flights[key]
	if ok && req.Priority < f.prio {
		f.prio = req.Priority
		s.limiter.Raise(key, req.Priority)
	}
	if !ok {
		fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &flight{done: make(chan struct{}), cancel: cancel, prio: req.Priority}
		s.flights[key] = f
		go s.run(fctx, key, req, f)
	}
	f.waiters++
	s.mu.Unlock()

	select {
	case <-f.done:
		return f.resp, f.err
	case <-ctx.Done():
		s.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			f.cancel()
			// Nobody listens: a new caller must start a fresh call, not join a cancelled one.
			if s.flights[key] == f {
				delete(s.flights, key)
			}
		}
		s.mu.Unlock()
		return domain.Response{}, ctx.Err()
	}
}

type flight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	prio    domain.Priority // the highest priority of the callers; guarded by Service.mu
	resp    domain.Response
	err     error
}

// cost is the price of the request in credits.
func (s *Service) cost(req domain.Request) int {
	if c, ok := s.cfg.Costs[req.Endpoint]; ok {
		return c
	}
	return 1
}

// fits fails fast for a request that can never be served: a background priority may spend only what
// the reserve leaves, so a dearer call would wait for ever.
func (s *Service) fits(req domain.Request) error {
	limit := s.cfg.CreditsPerMinute
	if req.Priority.Background() {
		limit -= s.cfg.Reserve()
	}
	if cost := s.cost(req); cost > limit {
		return &domain.Error{Reason: domain.ReasonInvalid, Credits: domain.NoCredits,
			Message: fmt.Sprintf("%s costs %d credits, %s requests can spend at most %d per minute", req.Endpoint, cost, req.Priority, limit)}
	}
	return nil
}

func (s *Service) run(ctx context.Context, key string, req domain.Request, f *flight) {
	f.resp, f.err = s.attempt(ctx, key, f, req)
	s.mu.Lock()
	if s.flights[key] == f {
		delete(s.flights, key)
	}
	var de *domain.Error
	// "No data" and an invalid request (an API 400 for parameters the catalog accepted) are answers
	// the next identical call would get again: remembered, they cost no credits until NoDataTTL.
	if errors.As(f.err, &de) && (de.Reason == domain.ReasonNoData || de.Reason == domain.ReasonInvalid) {
		if len(s.noData) >= maxNoData {
			s.pruneNoDataLocked()
		}
		s.noData[key] = noDataEntry{until: s.now().Add(s.cfg.NoDataTTL), err: de}
	}
	s.mu.Unlock()
	f.cancel()
	close(f.done)
}

func (s *Service) pruneNoDataLocked() {
	now := s.now()
	for k, e := range s.noData {
		if !now.Before(e.until) {
			delete(s.noData, k)
		}
	}
	if len(s.noData) >= maxNoData {
		clear(s.noData)
	}
}

// attempt makes the call until it succeeds or fails for good. Each try pays for its own credits.
// A 429 does not count as a try: everyone waits for the next minute, and the call goes again.
func (s *Service) attempt(ctx context.Context, key string, f *flight, req domain.Request) (domain.Response, error) {
	cost := s.cost(req)
	var last error
	limited := 0
	for try := 0; try < s.cfg.MaxAttempts; {
		ticket, err := s.limiter.Acquire(ctx, key, s.priority(f), cost)
		if err != nil {
			return domain.Response{}, err
		}
		sent := s.now()
		resp, err := s.fetch.Fetch(ctx, req)
		if ctx.Err() != nil {
			// The request may have reached the server, so its credits stay spent.
			s.limiter.Done(ticket, Feedback{Credits: domain.NoCredits})
			return domain.Response{}, ctx.Err()
		}
		var de *domain.Error
		if err == nil {
			s.limiter.Done(ticket, Feedback{Credits: resp.Credits})
			s.spent(cost)
			resp.Sent = sent
			return resp, nil
		}
		if !errors.As(err, &de) {
			de = &domain.Error{Reason: domain.ReasonUnavailable, Credits: domain.NoCredits, Err: err}
		}
		s.limiter.Done(ticket, Feedback{Credits: de.Credits, RateLimited: de.Reason == domain.ReasonRateLimited})
		if de.Reason != domain.ReasonRateLimited {
			limited = 0
		}
		switch de.Reason {
		case domain.ReasonRateLimited:
			limited++
			s.log.WarnContext(ctx, "twelvedata rate limited", "endpoint", req.Endpoint, "consecutive", limited)
			if limited >= maxRateLimited {
				return domain.Response{}, de
			}
			continue
		case domain.ReasonUnavailable:
			s.spent(cost)
			last = de
			try++
			if try < s.cfg.MaxAttempts {
				if err := s.sleep(ctx, s.backoff(try)); err != nil {
					return domain.Response{}, err
				}
			}
		default:
			s.spent(cost)
			return domain.Response{}, de
		}
	}
	return domain.Response{}, last
}

func (s *Service) priority(f *flight) domain.Priority {
	s.mu.Lock()
	defer s.mu.Unlock()
	return f.prio
}

func (s *Service) spent(n int) {
	if s.metrics != nil {
		s.metrics.CreditsSpent(n)
	}
}

// backoff is base * 2^(try-1) up to the maximum, with up to a quarter of jitter.
func (s *Service) backoff(try int) time.Duration {
	d := s.cfg.BackoffBase
	for i := 1; i < try && d < s.cfg.BackoffMax; i++ {
		d *= 2
	}
	d = min(d, s.cfg.BackoffMax)
	if d > 0 {
		d += rand.N(d/4 + 1)
	}
	return d
}

func realSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
