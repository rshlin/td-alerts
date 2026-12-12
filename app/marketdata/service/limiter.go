package service

import (
	"context"
	"sync"
	"time"

	"td-alerts/app/marketdata/domain"
)

// Clock is the time the limiter lives by. Tests replace it.
type Clock struct {
	Now       func() time.Time
	AfterFunc func(d time.Duration, f func()) (stop func() bool)
}

// RealClock is the wall clock.
func RealClock() Clock {
	return Clock{
		Now: time.Now,
		AfterFunc: func(d time.Duration, f func()) func() bool {
			return time.AfterFunc(d, f).Stop
		},
	}
}

// Ticket is a granted right to spend credits in one minute window.
type Ticket struct {
	window time.Time
	cost   int
}

// Feedback is what an answer tells the limiter. The zero value is not valid: use domain.NoCredits.
type Feedback struct {
	Credits     domain.Credits
	RateLimited bool // the answer was a 429
}

// Limiter hands out credits of one calendar-minute window. It knows no particular budget: the size
// comes from its configuration, and the api-credits-left header can only lower what is left within
// the current minute.
type Limiter struct {
	budget  int
	reserve int
	clock   Clock

	mu       sync.Mutex
	window   time.Time   // start of the current minute
	granted  int         // credits granted in the window
	inFlight int         // tickets of the current window that have no answer yet
	pausedTo time.Time   // 429: nobody is served before this instant
	queue    []*waiter   // in arrival order; served by priority, then arrival
	timer    func() bool // pending wake-up at the next minute, nil when none
}

type waiter struct {
	tag     string
	prio    domain.Priority
	cost    int
	granted bool
	ticket  Ticket
	ready   chan struct{}
}

// NewLimiter builds a limiter of budget credits per minute. Background priorities leave the last
// reserve credits of the minute to the foreground.
func NewLimiter(budget, reserve int, clock Clock) *Limiter {
	return &Limiter{budget: budget, reserve: reserve, clock: clock}
}

// Acquire waits until cost credits are available for the priority and takes them. A cancelled context
// stops the wait and takes nothing.
func (l *Limiter) Acquire(ctx context.Context, tag string, prio domain.Priority, cost int) (Ticket, error) {
	if err := ctx.Err(); err != nil {
		return Ticket{}, err
	}
	w := &waiter{tag: tag, prio: prio, cost: cost, ready: make(chan struct{})}
	l.mu.Lock()
	l.queue = append(l.queue, w)
	l.dispatchLocked()
	l.mu.Unlock()

	select {
	case <-w.ready:
		return w.ticket, nil
	case <-ctx.Done():
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if w.granted {
		// Granted at the same moment as the cancel: give the credits back, nothing was sent.
		l.refundLocked(w.ticket)
		l.dispatchLocked()
		return Ticket{}, ctx.Err()
	}
	for i, q := range l.queue {
		if q == w {
			l.queue = append(l.queue[:i], l.queue[i+1:]...)
			break
		}
	}
	l.dispatchLocked()
	return Ticket{}, ctx.Err()
}

// Done reports the answer to a request. It frees the in-flight slot, applies the credit headers
// when the request belongs to the current minute, and stops everyone after a 429 until the next minute.
// It reports whether the ticket belongs to the current minute: an answer of an earlier one is ignored.
func (l *Limiter) Done(t Ticket, fb Feedback) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rollLocked()
	if !t.window.Equal(l.window) {
		return false // an answer from an earlier minute says nothing about this one
	}
	l.inFlight--
	if fb.RateLimited {
		l.pausedTo = l.window.Add(time.Minute)
	}
	left := fb.Credits.Left
	if left < 0 && fb.Credits.Used >= 0 {
		left = l.budget - fb.Credits.Used
	}
	if left >= 0 {
		// The server has counted what it answered; what is still in flight is not counted yet.
		// The header can only lower what remains: min(own, left - in flight).
		avail := max(left-l.inFlight, 0)
		if own := l.budget - l.granted; avail < own {
			l.granted += own - avail
		}
	}
	l.dispatchLocked()
	return true
}

// Remaining is the credits that can still be granted in the current minute.
func (l *Limiter) Remaining() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rollLocked()
	return l.budget - l.granted
}

// Raise gives the waiters with the tag at least the priority. It has no effect on a waiter that is
// already granted. It lets a caller with a higher priority join an in-flight call that still waits.
func (l *Limiter) Raise(tag string, prio domain.Priority) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, w := range l.queue {
		if w.tag == tag && prio < w.prio {
			w.prio = prio
		}
	}
	l.dispatchLocked()
}

// Waiting is the number of requests that wait for credits.
func (l *Limiter) Waiting() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.queue)
}

// rollLocked starts a new window when the calendar minute has changed.
func (l *Limiter) rollLocked() {
	now := l.clock.Now()
	if start := now.Truncate(time.Minute); !start.Equal(l.window) {
		l.window = start
		l.granted = 0
		l.inFlight = 0
	}
	if !l.pausedTo.IsZero() && !now.Before(l.pausedTo) {
		l.pausedTo = time.Time{}
	}
}

func (l *Limiter) refundLocked(t Ticket) {
	l.rollLocked()
	if !t.window.Equal(l.window) {
		return
	}
	l.granted = max(l.granted-t.cost, 0)
	l.inFlight--
}

// dispatchLocked grants credits to waiters, the highest priority first and the oldest first within a
// priority. The first waiter that cannot be served stops the pass, so a lower priority never overtakes
// it. When someone still waits, a timer wakes the limiter at the next minute.
func (l *Limiter) dispatchLocked() {
	l.rollLocked()
	for len(l.queue) > 0 && l.pausedTo.IsZero() {
		best := 0
		for i, w := range l.queue {
			if w.prio < l.queue[best].prio {
				best = i
			}
		}
		w := l.queue[best]
		need := w.cost
		if w.prio.Background() {
			need += l.reserve
		}
		if l.budget-l.granted < need {
			break
		}
		l.queue = append(l.queue[:best], l.queue[best+1:]...)
		l.granted += w.cost
		l.inFlight++
		w.granted = true
		w.ticket = Ticket{window: l.window, cost: w.cost}
		close(w.ready)
	}
	if len(l.queue) > 0 && l.timer == nil {
		next := l.window.Add(time.Minute)
		l.timer = l.clock.AfterFunc(next.Sub(l.clock.Now()), func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.timer = nil
			l.dispatchLocked()
		})
	}
}
