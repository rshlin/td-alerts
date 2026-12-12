package app

import (
	"fmt"
	"slices"
	"sync"
	"testing"

	"td-alerts/internal/domain"
)

// Connections and rule changes ask for new symbols at the same time. If two of them got
// different answers, a symbol's ticks would miss its rules.
func TestPlacementIsEvenAndTheSameForAll(t *testing.T) {
	const symbols, askers, shards = 8, 8, 4
	p := &placement{shards: shards}
	answers := make([][symbols]int, askers)
	var asking sync.WaitGroup
	for a := range askers {
		asking.Go(func() {
			for i := range symbols {
				symbol := (i + a) % symbols
				answers[a][symbol] = p.of(domain.HashSymbol(fmt.Appendf(nil, "S%04d", symbol)))
			}
		})
	}
	asking.Wait()
	count := make([]int, shards)
	for symbol, shard := range answers[0] {
		count[shard]++
		for a := range answers {
			if answers[a][symbol] != shard {
				t.Errorf("symbol %d is on shards %d and %d", symbol, shard, answers[a][symbol])
			}
		}
	}
	if !slices.Equal(count, []int{2, 2, 2, 2}) {
		t.Errorf("symbols by shard: %v", count)
	}
}
