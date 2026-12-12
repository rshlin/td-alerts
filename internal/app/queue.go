package app

import (
	"sync"
	"time"
)

// workQueue processes items one at a time and in the order they were put, either in its
// own goroutine or, while that would only add a wake-up, in the goroutine that puts them.
//
// Whoever holds mu takes items and processes them. An item is never forgotten: after put
// has queued it, either the goroutine of run has a wake-up pending, or the caller gets mu,
// or the holder of mu has yet to look at the queue again in runInline or drain.
type workQueue[T any] struct {
	items   chan T
	process func(T)
	mu      sync.Mutex
	wake    chan struct{} // capacity 1
}

func newWorkQueue[T any](depth int, process func(T)) *workQueue[T] {
	return &workQueue[T]{items: make(chan T, depth), process: process, wake: make(chan struct{}, 1)}
}

// put waits for room and returns how long that took. With inline the caller processes the
// item and those before it, unless another goroutine is at it.
func (q *workQueue[T]) put(item T, inline bool) (blocked time.Duration) {
	select {
	case q.items <- item:
	default:
		start := time.Now()
		q.items <- item
		blocked = time.Since(start)
	}
	if inline {
		q.runInline()
	} else {
		q.signal()
	}
	return blocked
}

func (q *workQueue[T]) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// runInline processes at most what is queued now, so that other producers cannot keep the
// caller here.
func (q *workQueue[T]) runInline() {
	if q.mu.TryLock() {
		for range len(q.items) { // nobody else takes items now
			q.next()
		}
		q.mu.Unlock()
		if len(q.items) > 0 {
			q.signal()
		}
	}
}

func (q *workQueue[T]) drain() {
	for len(q.items) > 0 && q.mu.TryLock() {
		for q.next() {
		}
		q.mu.Unlock()
	}
}

// next needs mu.
func (q *workQueue[T]) next() bool {
	select {
	case item := <-q.items:
		q.process(item)
		return true
	default:
		return false
	}
}

// run works until close, which must come after the last put has returned.
func (q *workQueue[T]) run() {
	for range q.wake {
		q.drain()
	}
	q.drain()
}

func (q *workQueue[T]) close() { close(q.wake) }
