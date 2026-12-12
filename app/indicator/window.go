package indicator

// window is a fixed-size ring of the last n values with running sums. The sums are
// rebuilt from the ring once per n pushes, so rounding drift stays bounded while the
// cost per push stays O(1) amortised.
type window struct {
	buf    []float64
	next   int
	count  int
	sum    float64
	sumSq  float64
	pushes int
}

func newWindow(n int) *window { return &window{buf: make([]float64, n)} }

// push adds x, dropping the oldest value once the window is full.
func (w *window) push(x float64) {
	n := len(w.buf)
	if w.count == n {
		old := w.buf[w.next]
		w.sum -= old
		w.sumSq -= old * old
	} else {
		w.count++
	}
	w.buf[w.next] = x
	w.next = (w.next + 1) % n
	w.sum += x
	w.sumSq += x * x
	if w.pushes++; w.pushes%n == 0 {
		w.rebuild()
	}
}

func (w *window) rebuild() {
	w.sum, w.sumSq = 0, 0
	for _, v := range w.buf[:w.count] {
		w.sum += v
		w.sumSq += v * v
	}
}

func (w *window) full() bool { return w.count == len(w.buf) }

// oldest returns the value that the next push would drop (valid when full).
func (w *window) oldest() float64 { return w.buf[w.next] }
