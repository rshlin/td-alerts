package app

import (
	"sync"
	"sync/atomic"

	"td-alerts/internal/domain"
)

const anySymbol = "*"

// placement says which shard a symbol belongs to. A tick, a rule and a pair's need for
// ticks must agree on that for as long as the engine runs, so all of them ask here and an
// answer never changes.
//
// Symbols whose hashes share a bucket share a shard. The buckets get the shards in turn as
// they are first asked for: a few symbols are spread evenly, where a hash modulo the
// number of shards often puts most of them on one.
type placement struct {
	shards int
	byHash bool // modulo instead
	mu     sync.Mutex
	used   int // buckets that have a shard
	// buckets hold the shard plus 1, 0 = not asked for yet. Written under mu.
	buckets [4096]atomic.Int32
}

func (p *placement) of(hash uint64) int {
	if p.byHash {
		return int(hash % uint64(p.shards))
	}
	bucket := &p.buckets[hash%uint64(len(p.buckets))]
	if shard := bucket.Load(); shard > 0 {
		return int(shard - 1)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if bucket.Load() == 0 {
		bucket.Store(int32(p.used%p.shards + 1))
		p.used++
	}
	return int(bucket.Load() - 1)
}

// ofRules returns the range of shards that evaluate rules on symbol.
func (p *placement) ofRules(symbol string) (from, to int) {
	if symbol == anySymbol {
		return 0, p.shards
	}
	i := p.of(domain.HashSymbol([]byte(symbol)))
	return i, i + 1
}
