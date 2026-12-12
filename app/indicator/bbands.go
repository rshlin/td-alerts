package indicator

import "math"

// bbands are Bollinger Bands around a simple moving average with the population
// standard deviation.
type bbands struct {
	price price
	sd    float64
	win   *window
}

func (i *bbands) Update(bar Bar) { i.win.push(i.price(bar)) }

func (i *bbands) Value(output string) (float64, bool) {
	if !i.win.full() {
		return 0, false
	}
	n := float64(len(i.win.buf))
	mid := i.win.sum / n
	dev := math.Sqrt(max(0, i.win.sumSq/n-mid*mid))
	if output == "" {
		output = DefaultOutput("bbands")
	}
	switch output {
	case "middle_band":
		return mid, true
	case "upper_band":
		return mid + i.sd*dev, true
	case "lower_band":
		return mid - i.sd*dev, true
	}
	return 0, false
}

func (i *bbands) Ready() bool { return i.win.full() }
