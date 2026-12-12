// Package domain holds the rules of symbol ownership across instances: lease keys, the
// rendezvous choice of an owner among the live members, and the errors of fencing.
package domain

import (
	"fmt"
	"hash/fnv"
	"strings"

	"td-alerts/app/platform/apperr"
)

// EvalShard is the lease key of every EVAL: symbol: the eval stream has one owner.
const EvalShard = "EVAL"

// evalPrefix marks the symbols of the eval stream.
const evalPrefix = "EVAL:"

// Shard returns the lease key of symbol: EvalShard for an EVAL: symbol (and for EVAL
// itself), otherwise the symbol.
func Shard(symbol string) string {
	if symbol == EvalShard || strings.HasPrefix(symbol, evalPrefix) {
		return EvalShard
	}
	return symbol
}

// Score is the rendezvous weight of member for shard: FNV-64a of member + shard, mixed by
// the murmur3 finalizer. FNV alone orders ids that differ in one byte ("a", "b";
// "td-alerts-0", "td-alerts-1") the same way for most shards, so one member would own
// nearly everything.
func Score(member, shard string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(member))
	_, _ = h.Write([]byte(shard))
	x := h.Sum64()
	x ^= x >> 33
	x *= 0xff51afd7ed558ccd
	x ^= x >> 33
	x *= 0xc4ceb9fe1a85ec53
	x ^= x >> 33
	return x
}

// Owner returns the member with the highest Score for shard; a tie goes to the smaller
// id. ok is false when live is empty.
func Owner(live []string, shard string) (owner string, ok bool) {
	var best uint64
	for _, m := range live {
		s := Score(m, shard)
		if !ok || s > best || (s == best && m < owner) {
			owner, best, ok = m, s, true
		}
	}
	return owner, ok
}

// ErrFenced reports that a commit carried symbols this instance no longer holds the lease
// of. The store committed everything else and dropped those symbols' writes; the caller
// forgets the symbols in memory and goes on.
type ErrFenced struct {
	// Symbols are the symbols of the commit whose lease is not ours, as the commit named them.
	Symbols []string
}

func (e ErrFenced) Error() string {
	return fmt.Sprintf("cluster: lease lost for %s; their writes were dropped", strings.Join(e.Symbols, ", "))
}

// ErrNoOwner means no live instance holds the lease of a symbol right now, as while it
// moves between instances: retry shortly (503).
var ErrNoOwner = apperr.New(apperr.Unavailable, "no instance owns this symbol right now; retry shortly")
