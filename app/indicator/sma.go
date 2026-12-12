package indicator

type sma struct {
	price price
	win   *window
}

func (i *sma) Update(bar Bar) { i.win.push(i.price(bar)) }

func (i *sma) Value(output string) (float64, bool) {
	if (output != "sma" && output != "") || !i.win.full() {
		return 0, false
	}
	return i.win.sum / float64(len(i.win.buf)), true
}

func (i *sma) Ready() bool { return i.win.full() }
