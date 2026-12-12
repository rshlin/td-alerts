package app

import (
	"maps"
	"time"

	"td-alerts/internal/domain"
)

const anySymbol = "*"

// message holds a batch with its pool or a command. Ticks and commands share one
// channel per shard: a command takes effect after the ticks queued before it.
type message struct {
	batch *domain.Batch
	pool  *domain.BatchPool // gets batch back
	cmd   *domain.Command
}

func shardOf(hash uint64, shards int) int { return int(hash % uint64(shards)) }

// shardsOf returns the range of shards that evaluate rules on symbol.
func shardsOf(symbol string, shards int) (from, to int) {
	if symbol == anySymbol {
		return 0, shards
	}
	i := shardOf(domain.HashSymbol([]byte(symbol)), shards)
	return i, i + 1
}

// router hands the decoded ticks of one connection to the shards. It belongs to the
// goroutine of that connection.
type router struct {
	engine *Engine
	pool   *domain.BatchPool
	filled []*domain.Batch // by shard, nil = no ticks waiting
}

func newRouter(e *Engine) router {
	shards := len(e.shards)
	return router{
		engine: e,
		// For each shard at most queueDepth batches wait in the channel, one is being
		// applied and one is filled or waits to be sent. With one more batch than can
		// be in use when Get is called, Get never blocks: all waiting is in send.
		pool:   domain.NewBatchPool(shards*(queueDepth+2), e.settings.BatchTicks),
		filled: make([]*domain.Batch, shards),
	}
}

// scatter copies the ticks of src, received at recv, into the batches of their shards
// and sends the full ones.
func (r *router) scatter(src *domain.Batch, recv int64) {
	for i := range src.Ticks {
		t := &src.Ticks[i]
		t.Recv = recv
		shard := shardOf(t.SymHash, len(r.filled))
		b := r.filled[shard]
		if b == nil {
			b = r.pool.Get()
			r.filled[shard] = b
		}
		b.CopyTick(src, i)
		if len(b.Ticks) >= r.engine.settings.BatchTicks {
			r.send(shard)
		}
	}
}

// flush sends the batches that are not full.
func (r *router) flush() {
	for shard, b := range r.filled {
		if b != nil {
			r.send(shard)
		}
	}
}

func (r *router) send(shard int) {
	m := message{batch: r.filled[shard], pool: r.pool}
	r.filled[shard] = nil
	in := r.engine.shards[shard].in
	select {
	case in <- m:
	default:
		start := time.Now()
		in <- m
		r.engine.blockedNS.Add(int64(time.Since(start)))
	}
}

// merge combines the acks of the shards into one per rule.
func merge(acks []domain.Ack) []domain.RuleAck {
	var merged []domain.RuleAck
	// The wildcard rules of a command name the same symbols and share this map.
	symbolN := map[string]uint64{}
	wildcards := map[string]bool{} // already in merged: every shard answers for them
	for _, ack := range acks {
		copied := false
		for _, r := range ack.Rules {
			if r.SymbolN == nil {
				merged = append(merged, r)
				continue
			}
			if !copied {
				maps.Copy(symbolN, r.SymbolN)
				copied = true
			}
			if !wildcards[r.RuleID] {
				wildcards[r.RuleID] = true
				r.SymbolN = symbolN
				merged = append(merged, r)
			}
		}
	}
	return merged
}
