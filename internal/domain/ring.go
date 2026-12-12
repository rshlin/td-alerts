package domain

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

func (r *ring[T]) grow() {
	grown := ring[T]{buf: make([]T, max(8, 2*len(r.buf))), head: r.head, tail: r.tail}
	for pos := r.head; pos != r.tail; pos++ {
		*grown.at(pos) = *r.at(pos)
	}
	*r = grown
}

// sumQueue is a FIFO queue that knows its sum. It never subtracts, so errors do
// not accumulate and an overflow ends when its cause leaves. It is a two-stack
// queue in one ring: elements before mid hold the sum of themselves and
// everything up to mid, elements from mid on hold their own value.
type sumQueue struct {
	ring[float64]
	mid  uint64
	back float64 // sum of the elements from mid on
}

func (q *sumQueue) push(v float64) {
	q.ring.push(v)
	q.back += v
}

// addToLast must not be called between a pop and the next push.
func (q *sumQueue) addToLast(v float64) {
	*q.at(q.tail - 1) += v
	q.back += v
}

// pop takes amortized constant time: every element is moved to the front once.
func (q *sumQueue) pop() {
	if q.head == q.mid {
		sum := 0.0
		for pos := q.tail; pos != q.head; pos-- {
			v := q.at(pos - 1)
			sum += *v
			*v = sum
		}
		q.mid, q.back = q.tail, 0
	}
	q.head++
}

func (q *sumQueue) sum() float64 {
	if q.head == q.mid {
		return q.back
	}
	return *q.at(q.head) + q.back
}
