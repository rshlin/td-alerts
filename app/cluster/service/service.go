package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"td-alerts/app/cluster/domain"
)

// Service is the Ownership of one instance among several on one database. Run drives it;
// tests may drive it with Step instead.
type Service struct {
	cfg   Config
	id    string
	store Store
	now   func() time.Time
	log   *slog.Logger

	mu     sync.RWMutex
	owned  map[string]bool
	wanted map[string][]string // by source
	subs   []*subscriber

	// The fields below belong to the goroutine that calls Step and Leave.
	releasing  map[string]*release
	lastRenew  time.Time // local time before the last successful renewal
	lastResync time.Time

	stop     chan struct{}
	stopOnce sync.Once
}

var _ Ownership = (*Service)(nil)

// release is a voluntary Lost waiting for its subscribers' Done before the lease is deleted.
type release struct {
	acked    chan struct{}
	deadline time.Time
}

// Option configures a Service.
type Option func(*Service)

// WithClock sets the local clock; it only paces resyncs and tells when the leases have
// surely expired without a renewal. Lease times are the database's.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithLogger sets the logger (default slog.Default()).
func WithLogger(l *slog.Logger) Option { return func(s *Service) { s.log = l } }

// New returns the Service of instance id over store.
func New(cfg Config, id string, store Store, opts ...Option) *Service {
	s := &Service{
		cfg: cfg, id: id, store: store, now: time.Now, log: slog.Default(),
		owned: map[string]bool{}, wanted: map[string][]string{}, releasing: map[string]*release{},
		stop: make(chan struct{}),
	}
	for _, o := range opts {
		o(s)
	}
	return s
}

// ID returns the instance id.
func (s *Service) ID() string { return s.id }

// Owns reports whether this instance holds the lease of symbol's key.
func (s *Service) Owns(symbol string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.owned[domain.Shard(symbol)]
}

// Owned returns the lease keys this instance holds, sorted.
func (s *Service) Owned() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Sorted(maps.Keys(s.owned))
}

// Changes returns a new subscription to ownership changes; it closes when the Service
// has left.
func (s *Service) Changes() <-chan Change {
	sub := newSubscriber()
	s.mu.Lock()
	s.subs = append(s.subs, sub)
	s.mu.Unlock()
	go sub.pump(s.stop)
	return sub.ch
}

// SetWanted replaces the symbols source wants owned; the next Step acts on it.
func (s *Service) SetWanted(source string, symbols []string) {
	s.mu.Lock()
	s.wanted[source] = slices.Clone(symbols)
	s.mu.Unlock()
}

// RefreshWanted reads the symbols of every stored rule into the source "rules". Run calls
// it every Resync; call it on a rule-change notification too.
func (s *Service) RefreshWanted(ctx context.Context) error {
	symbols, err := s.store.RuleSymbols(ctx)
	if err != nil {
		return fmt.Errorf("cluster: wanted symbols: %w", err)
	}
	s.SetWanted("rules", symbols)
	return nil
}

// OwnerURL returns the advertise URL of the current lease holder of symbol's key, never
// the hash owner: with no holder, or while this instance is releasing the key, it is
// domain.ErrNoOwner (retry).
func (s *Service) OwnerURL(symbol string) (string, bool, error) {
	key := domain.Shard(symbol)
	if s.Owns(key) {
		return s.cfg.AdvertiseURL, true, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.Heartbeat)
	defer cancel()
	owner, url, err := s.store.Holder(ctx, key)
	if err != nil {
		if errors.Is(err, domain.ErrNoOwner) {
			return "", false, err
		}
		return "", false, errors.Join(domain.ErrNoOwner, fmt.Errorf("cluster: lease holder of %s: %w", key, err))
	}
	if owner == s.id || url == "" {
		return "", false, domain.ErrNoOwner
	}
	return url, false, nil
}

// Run heartbeats every Heartbeat until ctx ends, then leaves the cluster: it releases its
// leases (after its subscribers flushed them, bounded by half the TTL) and deletes its
// member row, so the others take its symbols at once.
func (s *Service) Run(ctx context.Context) error {
	t := time.NewTicker(s.cfg.Heartbeat)
	defer t.Stop()
	for {
		if err := s.Step(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("cluster heartbeat failed", "instance", s.id, "error", err)
		}
		select {
		case <-ctx.Done():
			leaveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.LeaseTTL)
			defer cancel()
			return s.Leave(leaveCtx)
		case <-t.C:
		}
	}
}

// Step is one heartbeat: delete the acknowledged voluntary releases, heartbeat and read
// the live set, release the keys this instance is no longer the computed owner of, renew
// the rest, and take the free keys it is the computed owner of.
func (s *Service) Step(ctx context.Context) error {
	start := s.now()
	if !s.lastRenew.IsZero() && start.Sub(s.lastRenew) > s.cfg.LeaseTTL {
		// No renewal for a whole TTL: the leases have surely expired.
		s.lose(start, s.ownedKeys(), false)
	}
	if s.lastResync.IsZero() || start.Sub(s.lastResync) >= s.cfg.Resync {
		if err := s.RefreshWanted(ctx); err != nil {
			s.log.Warn("cluster resync failed", "instance", s.id, "error", err)
		} else {
			s.lastResync = start
		}
	}
	if err := s.finishReleases(ctx, start); err != nil {
		return err
	}
	live, err := s.store.Heartbeat(ctx, s.id, s.cfg.AdvertiseURL, s.cfg.LeaseTTL)
	if err != nil {
		return fmt.Errorf("cluster: heartbeat: %w", err)
	}
	if !slices.Contains(live, s.id) {
		live = append(live, s.id)
	}
	mine := map[string]bool{}
	for _, key := range s.wantedKeys() {
		if owner, _ := domain.Owner(live, key); owner == s.id {
			mine[key] = true
		}
	}
	var keep, drop []string
	for _, key := range s.ownedKeys() {
		if mine[key] {
			keep = append(keep, key)
		} else {
			drop = append(drop, key)
		}
	}
	s.lose(start, drop, true)

	renewed, err := s.store.Renew(ctx, s.id, s.cfg.LeaseTTL, keep)
	if err != nil {
		return fmt.Errorf("cluster: renew: %w", err)
	}
	s.lastRenew = start
	if len(renewed) < len(keep) {
		s.lose(start, without(keep, renewed), false)
	}

	var want []string
	s.mu.RLock()
	for key := range mine {
		if !s.owned[key] {
			want = append(want, key)
		}
	}
	s.mu.RUnlock()
	if len(want) == 0 {
		return nil
	}
	slices.Sort(want)
	acquired, err := s.store.Acquire(ctx, s.id, s.cfg.LeaseTTL, want)
	if err != nil {
		return fmt.Errorf("cluster: acquire: %w", err)
	}
	if len(acquired) == 0 {
		return nil
	}
	slices.Sort(acquired)
	s.mu.Lock()
	for _, key := range acquired {
		s.owned[key] = true
		delete(s.releasing, key)
	}
	subs := slices.Clone(s.subs)
	s.mu.Unlock()
	for _, sub := range subs {
		sub.push(Change{Gained: acquired})
	}
	return nil
}

// Leave gives up every key: Lost to the subscribers, then, once they are done or after half
// the TTL, deletes the acknowledged leases and the member row, and closes the
// subscriptions. The Service must not be stepped afterwards.
func (s *Service) Leave(ctx context.Context) error {
	now := s.now()
	s.lose(now, s.ownedKeys(), true)
	waitCtx, cancel := context.WithTimeout(ctx, s.cfg.LeaseTTL/2)
	defer cancel()
	for _, r := range s.releasing {
		select {
		case <-r.acked:
		case <-waitCtx.Done():
		}
	}
	var errs []error
	if err := s.finishReleases(ctx, now); err != nil {
		errs = append(errs, err)
	}
	if err := s.store.Leave(ctx, s.id); err != nil {
		errs = append(errs, fmt.Errorf("cluster: leave: %w", err))
	}
	s.stopOnce.Do(func() { close(s.stop) })
	return errors.Join(errs...)
}

// lose drops keys from the owned set and sends Lost. A voluntary loss keeps the lease until
// the subscribers are done (finishReleases deletes it then); an involuntary one has no
// lease left to delete.
func (s *Service) lose(now time.Time, keys []string, voluntary bool) {
	if len(keys) == 0 {
		return
	}
	keys = slices.Sorted(slices.Values(keys))
	s.mu.Lock()
	for _, key := range keys {
		delete(s.owned, key)
	}
	subs := slices.Clone(s.subs)
	s.mu.Unlock()

	r := &release{acked: make(chan struct{}), deadline: now.Add(s.cfg.LeaseTTL)}
	var pending atomic.Int64
	pending.Store(int64(len(subs)))
	if len(subs) == 0 {
		close(r.acked)
	}
	for _, sub := range subs {
		var once sync.Once
		sub.push(Change{Lost: keys, done: func() {
			once.Do(func() {
				if pending.Add(-1) == 0 {
					close(r.acked)
				}
			})
		}})
	}
	for _, key := range keys {
		if voluntary {
			s.releasing[key] = r
		} else {
			delete(s.releasing, key)
		}
	}
}

// finishReleases deletes the leases of the voluntary releases every subscriber is done
// with; a release not acknowledged before its deadline is left to expire.
func (s *Service) finishReleases(ctx context.Context, now time.Time) error {
	var done []string
	for key, r := range s.releasing {
		select {
		case <-r.acked:
			done = append(done, key)
		default:
			if now.After(r.deadline) {
				delete(s.releasing, key)
			}
		}
	}
	if len(done) == 0 {
		return nil
	}
	slices.Sort(done)
	if err := s.store.Release(ctx, s.id, done); err != nil {
		return fmt.Errorf("cluster: release: %w", err)
	}
	for _, key := range done {
		delete(s.releasing, key)
	}
	return nil
}

func (s *Service) ownedKeys() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Collect(maps.Keys(s.owned))
}

// wantedKeys returns the lease keys of every source's symbols, EVAL always among them.
func (s *Service) wantedKeys() []string {
	keys := map[string]bool{domain.EvalShard: true}
	s.mu.RLock()
	for _, symbols := range s.wanted {
		for _, sym := range symbols {
			keys[domain.Shard(sym)] = true
		}
	}
	s.mu.RUnlock()
	return slices.Sorted(maps.Keys(keys))
}

// without returns the keys of all that are not in some.
func without(all, some []string) []string {
	var out []string
	for _, k := range all {
		if !slices.Contains(some, k) {
			out = append(out, k)
		}
	}
	return out
}
