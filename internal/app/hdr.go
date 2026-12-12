package app

import (
	"math"
	"math/bits"
	"math/rand/v2"
	"sync/atomic"
)

// HDR is a histogram of durations in ns. Each power of two is cut into 16 buckets,
// so a quantile is at most 1/16 too high.
//
// Record has a single caller at a time. Merge may read o meanwhile: buckets are
// loaded and stored atomically, but Record needs no atomic read-modify-write, which
// leaves it one plain load and one ordered store.
type HDR struct{ buckets [64][16]uint64 }

func (h *HDR) bucket(ns int64) *uint64 {
	v := uint64(max(ns, 0))
	shift := 59 - bits.LeadingZeros64(v) // leaves the five leading bits
	if shift < 0 {
		return &h.buckets[0][v&15]
	}
	return &h.buckets[(shift+1)&63][v>>shift&15]
}

// Record counts ns; a negative value counts as 0.
func (h *HDR) Record(ns int64) {
	b := h.bucket(ns)
	atomic.StoreUint64(b, *b+1)
}

// Merge adds o to h, which must belong to the caller.
func (h *HDR) Merge(o *HDR) {
	for i := range o.buckets {
		for j := range o.buckets[i] {
			h.buckets[i][j] += atomic.LoadUint64(&o.buckets[i][j])
		}
	}
}

// Quantile returns the upper end of the bucket that holds quantile q, 0 if h is
// empty. h must belong to the caller.
func (h *HDR) Quantile(q float64) int64 {
	var total uint64
	for i := range h.buckets {
		for _, n := range h.buckets[i] {
			total += n
		}
	}
	if total == 0 {
		return 0
	}
	left := max(uint64(math.Ceil(q*float64(total))), 1)
	for i := range h.buckets {
		for j, n := range h.buckets[i] {
			if n < left {
				left -= n
				continue
			}
			if i == 0 {
				return int64(j)
			}
			return int64(uint64(17+j)<<(i-1) - 1)
		}
	}
	return math.MaxInt64
}

// sharedHDR takes values from many goroutines. A random stripe per value keeps them
// from fighting over the cache line of the most common bucket.
type sharedHDR [16]struct {
	HDR
	_ [cacheLine]byte
}

func (s *sharedHDR) record(ns int64) {
	atomic.AddUint64(s[rand.Uint32()%uint32(len(s))].bucket(ns), 1)
}

func (s *sharedHDR) mergeInto(h *HDR) {
	for i := range s {
		h.Merge(&s[i].HDR)
	}
}
