package service

import (
	"cmp"
	"slices"

	cluster "td-alerts/app/cluster/domain"
	clustersvc "td-alerts/app/cluster/service"
)

// Ownership is the part of the cluster's ownership port (app/cluster/service)
// the stream uses. Shards are lease keys (cluster.Shard: every EVAL: symbol is
// one shard). Changes reports every shard gained and lost, the first ones
// included: the engine owns a shard only from its Gained on.
type Ownership interface {
	Owns(symbol string) bool
	Changes() <-chan clustersvc.Change
}

// Option configures an Engine.
type Option func(*Engine)

// WithOwnership makes the engine follow the cluster: it compiles every rule
// but evaluates them only on the symbols of the shards it restored since they
// were gained (RestoreSymbol), until it drops them (DropSymbol). Without it, or
// with clustersvc.Solo (which never reports a change), the engine owns every
// symbol.
func WithOwnership(o Ownership) Option {
	if _, solo := o.(clustersvc.Solo); solo || o == nil {
		return func(*Engine) {}
	}
	return func(e *Engine) {
		e.own = o
		e.owned = map[string]bool{}
	}
}

// mine reports whether the symbol's shard is restored here. Call it under the
// engine lock.
func (e *Engine) mine(symbol string) bool {
	return e.own == nil || e.owned[cluster.Shard(symbol)]
}

// Accepts reports whether ticks and bars of the symbol may reach the engine:
// its shard is restored here and the cluster still says this instance owns it.
// A shard the cluster has just lost stops at once, before Lost is handled.
func (e *Engine) Accepts(symbol string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.mine(symbol) && (e.own == nil || e.own.Owns(cluster.Shard(symbol)))
}

// DropSymbol forgets the shard of symbol in memory only: the state of its
// symbols, their rule pairs, warm-ups and pending evictions. It writes nothing,
// since another instance owns the shard now; the stored state is theirs.
func (e *Engine) DropSymbol(symbol string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.drop(cluster.Shard(symbol))
}

func (e *Engine) drop(shard string) {
	delete(e.owned, shard)
	for name := range e.syms {
		if cluster.Shard(name) == shard {
			delete(e.syms, name)
			e.book.Drop(name)
		}
	}
	for k := range e.warming {
		if cluster.Shard(k.symbol) == shard {
			e.stopWarming(k)
		}
	}
	for _, r := range e.rules {
		for name := range r.pairs {
			if cluster.Shard(name) == shard {
				delete(r.pairs, name)
			}
		}
	}
	e.evict = slices.DeleteFunc(e.evict, func(n string) bool { return cluster.Shard(n) == shard })
}

// RestoreSymbol takes over the shard of symbol from snap, the shard's stored
// state (Store.LoadSymbol; its Rules are ignored, the engine's own rules are
// used): in Restore's order it makes the pairs of the rules on the shard's
// symbols, then loads the last ticks, bars, rule states with their held steps
// and the previous steps; live pairs start warming as after a restart. Any
// state of the shard in memory is dropped first.
func (e *Engine) RestoreSymbol(symbol string, snap Snapshot) {
	e.mu.Lock()
	defer e.mu.Unlock()
	shard := cluster.Shard(symbol)
	e.drop(shard)
	if e.owned != nil {
		e.owned[shard] = true
	}
	ordered := make([]*rule, 0, len(e.rules))
	for _, r := range e.rules {
		ordered = append(ordered, r)
	}
	slices.SortFunc(ordered, func(a, b *rule) int { return cmp.Compare(a.seq, b.seq) })
	for _, r := range ordered {
		for _, name := range r.def.Symbols {
			if cluster.Shard(name) == shard {
				e.addPair(r, name)
			}
		}
	}
	e.restoreSymbols(snap, func(name string) bool { return cluster.Shard(name) == shard })
}
