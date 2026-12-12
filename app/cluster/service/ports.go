// Package service decides which symbols this instance owns: it heartbeats into the
// membership table, picks the owner of each wanted symbol by rendezvous hashing over the
// live members, and takes, renews and releases symbol leases. The stream, daily and news
// modules follow it through the Ownership port; Solo owns everything for a single
// instance (SQLite, one replica).
package service

import (
	"context"
	"sync"
	"time"
)

// Ownership is the port the stream, daily and news modules and the eval forwarding use.
//
// Symbols are matched by lease key (domain.Shard): every EVAL: symbol shares the key
// "EVAL", so Owns("EVAL:X") is Owns("EVAL:Y").
type Ownership interface {
	// Owns reports whether this instance holds the lease of symbol's key now.
	Owns(symbol string) bool
	// Changes returns a new subscription: every call gets its own channel, which receives
	// every ownership change from then on, in order. Call it once per consumer.
	Changes() <-chan Change
	// OwnerURL returns the advertise URL of the instance that holds symbol's lease; self is
	// true when that is this instance. With no holder (the symbol is moving) the error is
	// domain.ErrNoOwner, which is apperr.Unavailable: retry.
	OwnerURL(symbol string) (url string, self bool, err error)
	// SetWanted replaces the symbols one source wants owned ("rules", "eval"); sources never
	// overwrite each other. EVAL is always wanted.
	SetWanted(source string, symbols []string)
}

// Change is one ownership change, Lost before Gained. Its entries are lease keys: a
// symbol, or "EVAL" for every EVAL: symbol.
//
// Gained arrives after the lease is committed. On Lost the instance no longer owns the
// keys (Owns is false); a voluntary Lost keeps the lease in the database until every
// subscriber has called Done, so the consumer flushes the pending writes of those symbols
// under the fence first, then drops them from memory, then calls Done; only then is the
// lease deleted. A consumer that never calls Done delays the hand-over to the lease TTL.
type Change struct {
	Gained, Lost []string
	done         func()
}

// Done reports that the consumer has handled the change. Call it for every change;
// calls after the first, and on a Change without Lost, do nothing.
func (c Change) Done() {
	if c.done != nil {
		c.done()
	}
}

// Store is the membership and lease table. Every time is the database's clock.
type Store interface {
	// Heartbeat records that member me is alive at url and returns the members whose last
	// heartbeat is younger than ttl, me included.
	Heartbeat(ctx context.Context, me, url string, ttl time.Duration) (live []string, err error)
	// Renew extends to now+ttl the leases of keys that me holds and that have not expired,
	// and returns those it extended.
	Renew(ctx context.Context, me string, ttl time.Duration, keys []string) (renewed []string, err error)
	// Acquire takes the leases of keys that are free, expired or already me's, until
	// now+ttl, and returns those it took.
	Acquire(ctx context.Context, me string, ttl time.Duration, keys []string) (acquired []string, err error)
	// Release deletes me's leases of keys.
	Release(ctx context.Context, me string, keys []string) error
	// Leave deletes member me.
	Leave(ctx context.Context, me string) error
	// Holder returns the member holding an unexpired lease of key and its advertise URL, or
	// domain.ErrNoOwner.
	Holder(ctx context.Context, key string) (owner, url string, err error)
	// RuleSymbols returns the symbols of every stored rule, of every instance.
	RuleSymbols(ctx context.Context) ([]string, error)
}

// subscriber is one Changes channel; its queue is unbounded, so the heartbeat never waits
// for a slow consumer.
type subscriber struct {
	ch    chan Change
	wake  chan struct{}
	mu    sync.Mutex
	queue []Change
}

func newSubscriber() *subscriber {
	return &subscriber{ch: make(chan Change), wake: make(chan struct{}, 1)}
}

func (s *subscriber) push(c Change) {
	s.mu.Lock()
	s.queue = append(s.queue, c)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// pump delivers the queue in order until stop closes, then closes the channel.
func (s *subscriber) pump(stop <-chan struct{}) {
	defer close(s.ch)
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.mu.Unlock()
			select {
			case <-s.wake:
				continue
			case <-stop:
				return
			}
		}
		c := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		select {
		case s.ch <- c:
		case <-stop:
			return
		}
	}
}
