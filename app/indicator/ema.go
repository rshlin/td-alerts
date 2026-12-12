package indicator

// emaCore is an exponential moving average seeded with the simple average of its
// first period values, as Twelve Data does.
type emaCore struct {
	period int
	k      float64
	n      int
	sum    float64
	val    float64
}

func newEMACore(period int) *emaCore {
	return &emaCore{period: period, k: 2 / float64(period+1)}
}

// update adds x and reports whether the average has a value.
func (e *emaCore) update(x float64) bool {
	if e.n < e.period {
		e.sum += x
		e.n++
		if e.n == e.period {
			e.val = e.sum / float64(e.period)
		}
		return e.n == e.period
	}
	e.val += (x - e.val) * e.k
	return true
}

func (e *emaCore) ready() bool { return e.n == e.period }

type ema struct {
	price price
	core  *emaCore
}

func (i *ema) Update(bar Bar) { i.core.update(i.price(bar)) }

func (i *ema) Value(output string) (float64, bool) {
	if (output != "ema" && output != "") || !i.core.ready() {
		return 0, false
	}
	return i.core.val, true
}

func (i *ema) Ready() bool { return i.core.ready() }
