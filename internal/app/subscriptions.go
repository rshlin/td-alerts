package app

import (
	"sync/atomic"

	"td-alerts/internal/domain"
)

// subscription says that a shard needs the ticks of a symbol of another shard.
type subscription struct {
	hash  uint64 // of the symbol; a colliding name is forwarded too, and the shard skips it
	shard int
}

// subscriptionOf returns what r, a live rule, needs. ok is false if its shard gets all
// its ticks anyway.
func subscriptionOf(r *domain.Rule, shards int) (s subscription, ok bool) {
	if r.Pair == nil {
		return s, false
	}
	s.hash = domain.HashSymbol([]byte(r.Pair.OtherSymbol))
	s.shard, _ = shardsOf(r.Symbol, shards)
	return s, shardOf(s.hash, shards) != s.shard
}

// subscriptions counts the live rules per subscription. Engine.mu guards everything but
// the table, which the routers read.
type subscriptions struct {
	rules map[subscription]int
	table atomic.Pointer[map[uint64][]int] // symbol hash -> shards, never changed; nil = empty
}

// add must come before the rules are sent to their shard: these then get every tick from
// the first one that a router reads afterwards.
func (s *subscriptions) add(subs []subscription) {
	for _, sub := range subs {
		s.rules[sub]++
	}
	s.publish(subs)
}

// remove must come after the shard has dropped the rules.
func (s *subscriptions) remove(subs []subscription) {
	for _, sub := range subs {
		if s.rules[sub]--; s.rules[sub] == 0 {
			delete(s.rules, sub)
		}
	}
	s.publish(subs)
}

// publish makes a new table if subs is not empty.
func (s *subscriptions) publish(subs []subscription) {
	switch {
	case len(subs) == 0:
	case len(s.rules) == 0:
		s.table.Store(nil)
	default:
		table := make(map[uint64][]int, len(s.rules))
		for sub := range s.rules {
			table[sub.hash] = append(table[sub.hash], sub.shard)
		}
		s.table.Store(&table)
	}
}
