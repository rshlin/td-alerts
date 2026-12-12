package indicator

// macd follows Twelve Data: the signal line is an EMA that starts from zero at the
// first bar where macd and macd_signal are published, so its first value is
// macd*k. macd_hist appears one bar later.
type macd struct {
	price  price
	fast   *emaCore
	slow   *emaCore
	signal int
	k      float64
	start  int // 1-based bar of the first macd and macd_signal value
	n      int

	macd, sig, hist float64
	hasLine         bool
	hasHist         bool
}

func newMACD(p price, fast, slow, signal int) *macd {
	first := max(fast, slow)
	return &macd{
		price: p, fast: newEMACore(fast), slow: newEMACore(slow), signal: signal,
		k: 2 / float64(signal+1), start: max(first, first+signal-2),
	}
}

func (i *macd) Update(bar Bar) {
	x := i.price(bar)
	i.n++
	f, s := i.fast.update(x), i.slow.update(x)
	if !f || !s || i.n < i.start {
		return
	}
	i.macd = i.fast.val - i.slow.val
	if !i.hasLine {
		i.sig = i.macd * i.k
		i.hasLine = true
		return
	}
	i.sig += (i.macd - i.sig) * i.k
	i.hist = i.macd - i.sig
	i.hasHist = true
}

func (i *macd) Value(output string) (float64, bool) {
	if output == "" {
		output = DefaultOutput("macd")
	}
	switch output {
	case "macd":
		return i.macd, i.hasLine
	case "macd_signal":
		return i.sig, i.hasLine
	case "macd_hist":
		return i.hist, i.hasHist
	}
	return 0, false
}

func (i *macd) Ready() bool { return i.hasHist }
