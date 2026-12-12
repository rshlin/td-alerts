package indicator

// rsi is Wilder's relative strength index: the average gain and loss are seeded with
// simple averages of the first period changes, then smoothed.
type rsi struct {
	price  price
	period int
	n      int // closes seen
	prev   float64
	gain   float64
	loss   float64
	val    float64
	hasVal bool
}

func (i *rsi) Update(bar Bar) {
	x := i.price(bar)
	i.n++
	if i.n == 1 {
		i.prev = x
		return
	}
	d := x - i.prev
	i.prev = x
	up, down := 0.0, 0.0
	if d > 0 {
		up = d
	} else {
		down = -d
	}
	p := float64(i.period)
	switch {
	case i.n-1 <= i.period:
		i.gain += up
		i.loss += down
		if i.n-1 < i.period {
			return
		}
		i.gain /= p
		i.loss /= p
	default:
		i.gain = (i.gain*(p-1) + up) / p
		i.loss = (i.loss*(p-1) + down) / p
	}
	i.hasVal = true
	if t := i.gain + i.loss; t != 0 {
		i.val = 100 * i.gain / t
	} else {
		i.val = 0
	}
}

func (i *rsi) Value(output string) (float64, bool) {
	if (output != "rsi" && output != "") || !i.hasVal {
		return 0, false
	}
	return i.val, true
}

func (i *rsi) Ready() bool { return i.hasVal }
