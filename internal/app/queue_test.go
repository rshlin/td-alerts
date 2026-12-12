package app

import (
	"sync"
	"testing"
)

// The shards and the sequencer rely on this: nothing is lost or processed twice, items of
// one producer keep their order, and no two are processed at the same time.
func TestWorkQueueKeepsOrderWhoeverProcesses(t *testing.T) {
	const producers, each = 4, 20_000
	type item struct{ producer, n int }
	next := make([]int, producers) // unsynchronised on purpose: the race detector checks mu
	q := newWorkQueue(3, func(i item) {
		if i.n != next[i.producer] {
			t.Errorf("producer %d: item %d, want %d", i.producer, i.n, next[i.producer])
		}
		next[i.producer] = i.n + 1
	})
	var running, producing sync.WaitGroup
	running.Go(q.run)
	for p := range producers {
		producing.Go(func() {
			for n := range each {
				// One producer is always inline, one never, the others change.
				q.put(item{p, n}, p == 0 || p > 1 && n/(7*p)%2 == 0)
			}
		})
	}
	producing.Wait()
	q.close()
	running.Wait()
	for p, n := range next {
		if n != each {
			t.Errorf("producer %d: %d items processed, want %d", p, n, each)
		}
	}
}
