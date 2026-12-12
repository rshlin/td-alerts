package indicator

// roc is the rate of change in percent against the value period bars ago.
type roc struct {
	price  price
	win    *window // period+1 values: the oldest is the base
	val    float64
	hasVal bool
}

func (i *roc) Update(bar Bar) {
	i.win.push(i.price(bar))
	if !i.win.full() {
		return
	}
	// After the push the oldest element is the one period bars back.
	base, cur := i.win.oldest(), i.win.buf[(i.win.next+len(i.win.buf)-1)%len(i.win.buf)]
	i.hasVal = true
	if base == 0 {
		i.val = 0
		return
	}
	i.val = (cur/base - 1) * 100
}

func (i *roc) Value(output string) (float64, bool) {
	if (output != "roc" && output != "") || !i.hasVal {
		return 0, false
	}
	return i.val, true
}

func (i *roc) Ready() bool { return i.hasVal }
