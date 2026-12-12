package tdload

import (
	"bufio"
	"cmp"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Scrape is one read of /metrics: the value of every series, keyed by its name with labels as printed
// (`tdalerts_ticks_dropped_total{reason="x"}`).
type Scrape map[string]float64

// ParseMetrics reads the Prometheus text format; comments and malformed lines are skipped.
func ParseMetrics(r io.Reader) (Scrape, error) {
	out := Scrape{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.LastIndexByte(line, ' ')
		if i < 0 {
			continue
		}
		v, err := strconv.ParseFloat(line[i+1:], 64)
		if err != nil {
			continue
		}
		out[line[:i]] = v
	}
	return out, sc.Err()
}

// Family returns the series of one metric family (name, name{...}, name_bucket{...}, ...).
func (s Scrape) Family(name string) Scrape {
	out := Scrape{}
	for k, v := range s {
		if k == name || strings.HasPrefix(k, name+"{") || strings.HasPrefix(k, name+"_") {
			out[k] = v
		}
	}
	return out
}

// HistogramQuantile estimates quantile q of a histogram from its cumulative buckets, interpolating
// linearly inside a bucket as Prometheus does. ok is false when the histogram has no observations.
func (s Scrape) HistogramQuantile(name string, q float64) (v float64, ok bool) {
	type bucket struct{ le, n float64 }
	var bs []bucket
	for k, n := range s {
		rest, found := strings.CutPrefix(k, name+`_bucket{le="`)
		if !found {
			continue
		}
		le, err := strconv.ParseFloat(strings.TrimSuffix(rest, `"}`), 64)
		if err != nil {
			continue
		}
		bs = append(bs, bucket{le, n})
	}
	slices.SortFunc(bs, func(a, b bucket) int { return cmp.Compare(a.le, b.le) })
	if len(bs) == 0 || bs[len(bs)-1].n == 0 {
		return 0, false
	}
	rank := q * bs[len(bs)-1].n
	lo, below := 0.0, 0.0
	for _, b := range bs {
		if b.n >= rank {
			if math.IsInf(b.le, 1) {
				return lo, true
			}
			if b.n == below {
				return b.le, true
			}
			return lo + (b.le-lo)*(rank-below)/(b.n-below), true
		}
		lo, below = b.le, b.n
	}
	return lo, true
}

// Percentiles of a sample of durations.
type Percentiles struct {
	N             int
	P50, P95, P99 time.Duration
	Max           time.Duration
}

// Summarise sorts ds in place and returns its nearest-rank percentiles.
func Summarise(ds []time.Duration) Percentiles {
	if len(ds) == 0 {
		return Percentiles{}
	}
	slices.Sort(ds)
	at := func(q float64) time.Duration {
		i := int(math.Ceil(q*float64(len(ds)))) - 1
		return ds[max(0, min(i, len(ds)-1))]
	}
	return Percentiles{N: len(ds), P50: at(0.50), P95: at(0.95), P99: at(0.99), Max: ds[len(ds)-1]}
}
