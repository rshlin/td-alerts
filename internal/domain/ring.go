package domain

import "math"

// ring is a FIFO queue that doubles when full and never shrinks. Elements are
// addressed by absolute position, which stays valid when the ring grows.
type ring[T any] struct {
	buf        []T // the length is zero or a power of two
	head, tail uint64
}

func (r *ring[T]) empty() bool { return r.head == r.tail }

func (r *ring[T]) at(pos uint64) *T { return &r.buf[pos&uint64(len(r.buf)-1)] }

func (r *ring[T]) push(v T) {
	if r.tail-r.head == uint64(len(r.buf)) {
		r.grow()
	}
	*r.at(r.tail) = v
	r.tail++
}

// growth is the number of elements for which grow adds room.
func (r *ring[T]) growth() int { return max(8, len(r.buf)) }

func (r *ring[T]) grow() {
	grown := ring[T]{buf: make([]T, len(r.buf)+r.growth()), head: r.head, tail: r.tail}
	for pos := r.head; pos != r.tail; pos++ {
		*grown.at(pos) = *r.at(pos)
	}
	*r = grown
}

// wideSum is the unevaluated sum hi+lo, where hi is the sum rounded to float64
// and lo the rounding error. With about 106 bits, adding the prices or volumes of
// a window in any grouping gives the same hi.
type wideSum struct{ hi, lo float64 }

func (a wideSum) add(b wideSum) wideSum {
	s := a.hi + b.hi
	bb := s - a.hi
	e := (a.hi - (s - bb)) + (b.hi - bb) // the exact error of s
	e += a.lo + b.lo
	hi := s + e
	return wideSum{hi, e - (hi - s)}
}

// div corrects the quotient by its remainder. A plain hi/n can miss by one bit, and
// then the mean of n equal prices is not that price.
func (a wideSum) div(n float64) float64 {
	q := a.hi / n
	return q + (math.FMA(-q, n, a.hi)+a.lo)/n
}

// sumQueue is a FIFO queue that knows its sum. It never subtracts an element, so
// errors do not accumulate and an overflow ends when its cause leaves. It is a
// two-stack queue in one ring: elements before mid hold the sum of themselves and
// everything up to mid, elements from mid on hold their own value. The split moves
// although the content does not; wideSum keeps that out of the result.
type sumQueue struct {
	ring[wideSum]
	mid  uint64
	back wideSum // sum of the elements from mid on
}

func (q *sumQueue) push(v float64) {
	q.ring.push(wideSum{hi: v})
	q.back = q.back.add(wideSum{hi: v})
}

// addToLast must not be called between a pop and the next push.
func (q *sumQueue) addToLast(v float64) {
	last := q.at(q.tail - 1)
	*last = last.add(wideSum{hi: v})
	q.back = q.back.add(wideSum{hi: v})
}

// pop takes amortized constant time: every element is moved to the front once.
func (q *sumQueue) pop() {
	if q.head == q.mid {
		var sum wideSum
		for pos := q.tail; pos != q.head; pos-- {
			v := q.at(pos - 1)
			sum = sum.add(*v)
			*v = sum
		}
		q.mid, q.back = q.tail, wideSum{}
	}
	q.head++
}

func (q *sumQueue) sum() wideSum {
	if q.head == q.mid {
		return q.back
	}
	return q.at(q.head).add(q.back)
}
