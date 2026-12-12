package app

import (
	"fmt"
	"maps"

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
	ticks  int             // scattered since begin
	// forward is the table of subscriptions, nil = empty. It may change only while no
	// ticks are waiting: a forwarded tick that waited for longer than its subscription
	// lived could reach the shard in the place of those that came after it.
	forward *map[uint64][]int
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

// begin must be called before the first scatter and after every flush.
func (r *router) begin() {
	r.forward = r.engine.subscriptions.table.Load()
	r.ticks = 0
}

// scatter copies the ticks of src, received at recv, into the batches of their shards
// and sends the full ones.
func (r *router) scatter(src *domain.Batch, recv int64) {
	forward := r.forward
	r.ticks += len(src.Ticks)
	for i := range src.Ticks {
		t := &src.Ticks[i]
		t.Recv = recv
		r.fill(shardOf(t.SymHash, len(r.filled)), src, i)
		if forward == nil {
			continue
		}
		if shards := (*forward)[t.SymHash]; len(shards) > 0 {
			t.Flags |= domain.FlagForeign
			for _, shard := range shards {
				r.fill(shard, src, i)
			}
		}
	}
}

// fill copies src.Ticks[i] into the batch of a shard and sends it if it is full.
func (r *router) fill(shard int, src *domain.Batch, i int) {
	b := r.filled[shard]
	if b == nil {
		b = r.pool.Get()
		r.filled[shard] = b
	}
	b.CopyTick(src, i)
	if len(b.Ticks) >= r.engine.settings.BatchTicks {
		r.send(shard, false)
	}
}

// flush sends the batches that are not full.
func (r *router) flush() {
	inline := r.ticks <= r.engine.settings.InlineLimit
	for shard, b := range r.filled {
		if b != nil {
			r.send(shard, inline)
		}
	}
}

func (r *router) send(shard int, inline bool) {
	m := message{batch: r.filled[shard], pool: r.pool}
	r.filled[shard] = nil
	if blocked := r.engine.shards[shard].queue.put(m, inline); blocked > 0 {
		r.engine.blockedNS.Add(int64(blocked))
	}
}

// merge combines the acks of the shards into one per rule.
func merge(acks []domain.Ack) []domain.RuleAck {
	type wildcard struct {
		shards []map[string]uint64
		sizes  []byte // which shards and how many symbols on each
	}
	var merged []domain.RuleAck
	wildcards := map[string]*wildcard{} // by rule ID: every shard answers for them
	for _, ack := range acks {
		for _, r := range ack.Rules {
			if r.SymbolN != nil {
				w, known := wildcards[r.RuleID]
				if !known {
					w = &wildcard{}
					wildcards[r.RuleID] = w
				}
				w.shards = append(w.shards, r.SymbolN)
				w.sizes = fmt.Appendf(w.sizes, "%d:%d ", ack.Shard, len(r.SymbolN))
				if known {
					continue
				}
			}
			merged = append(merged, r)
		}
	}
	// The wildcard rules of a shard evaluate its first symbols, so those with equal sizes
	// name the same symbols and share a map.
	shared := map[string]map[string]uint64{}
	for i := range merged {
		w := wildcards[merged[i].RuleID]
		if w == nil {
			continue
		}
		all := shared[string(w.sizes)]
		if all == nil {
			all = map[string]uint64{}
			for _, symbolN := range w.shards {
				maps.Copy(all, symbolN)
			}
			shared[string(w.sizes)] = all
		}
		merged[i].SymbolN = all
	}
	return merged
}
