package indicator

import (
	"fmt"
	"math"
	"strings"
	"sync"
)

type price func(Bar) float64

var priceOf = map[string]price{
	"open":  func(b Bar) float64 { return b.Open },
	"high":  func(b Bar) float64 { return b.High },
	"low":   func(b Bar) float64 { return b.Low },
	"close": func(b Bar) float64 { return b.Close },
}

var catalog = sync.OnceValues(LoadCatalog)

// DefaultOutput returns the output Value reads when given an empty name: macd for
// macd, upper_band for bbands (the first line, as the organisers specified), the
// name itself otherwise. It is the single definition of the defaults.
func DefaultOutput(name string) string {
	switch name {
	case "macd":
		return "macd"
	case "bbands":
		return "upper_band"
	}
	return name
}

// New builds a local indicator by catalog name. params holds the API parameter
// names (time_period, series_type, fast_period, ...) with float64, int or string
// values; missing ones take the catalog default. An indicator that is not local, or
// a bbands ma_type other than SMA, is an error.
func New(name string, params map[string]any) (Indicator, error) {
	c, err := catalog()
	if err != nil {
		return nil, err
	}
	spec, ok := c.Lookup(name)
	if !ok || !spec.Local || !spec.Enabled {
		return nil, fmt.Errorf("indicator %q is not computed locally", name)
	}
	for k := range params {
		if _, known := spec.Parameters[k]; !known {
			return nil, fmt.Errorf("indicator %s: unknown parameter %q", name, k)
		}
	}
	p := paramReader{name: name, spec: spec, given: params}
	series := p.str("series_type")
	pr, ok := priceOf[series]
	if !ok {
		p.fail("series_type %q is not one of open, high, low, close", series)
	}
	var ind Indicator
	switch name {
	case "sma":
		ind = &sma{price: pr, win: newWindow(p.integer("time_period"))}
	case "ema":
		ind = &ema{price: pr, core: newEMACore(p.integer("time_period"))}
	case "rsi":
		ind = &rsi{price: pr, period: p.integer("time_period")}
	case "roc":
		ind = &roc{price: pr, win: newWindow(p.integer("time_period") + 1)}
	case "macd":
		ind = newMACD(pr, p.integer("fast_period"), p.integer("slow_period"), p.integer("signal_period"))
	case "bbands":
		if mt := p.str("ma_type"); !strings.EqualFold(mt, "SMA") {
			p.fail("ma_type %q is not computed locally", mt)
		}
		ind = &bbands{price: pr, sd: p.float("sd"), win: newWindow(p.integer("time_period"))}
	}
	if p.err != nil {
		return nil, p.err
	}
	return ind, nil
}

// paramReader resolves parameters against the catalog and keeps the first error.
type paramReader struct {
	name  string
	spec  Spec
	given map[string]any
	err   error
}

func (p *paramReader) fail(format string, args ...any) {
	if p.err == nil {
		p.err = fmt.Errorf("indicator %s: %s", p.name, fmt.Sprintf(format, args...))
	}
}

func (p *paramReader) value(key string) any {
	if v, ok := p.given[key]; ok {
		return v
	}
	return p.spec.Parameters[key].Default
}

func (p *paramReader) str(key string) string {
	s, ok := p.value(key).(string)
	if !ok {
		p.fail("%s must be a string", key)
	}
	return s
}

func (p *paramReader) float(key string) float64 {
	var f float64
	switch v := p.value(key).(type) {
	case float64:
		f = v
	case int:
		f = float64(v)
	default:
		p.fail("%s must be a number", key)
		return 0
	}
	par := p.spec.Parameters[key]
	if math.IsNaN(f) || math.IsInf(f, 0) || (par.Min != nil && f < *par.Min) || (par.Max != nil && f > *par.Max) {
		p.fail("%s = %v is out of range", key, f)
	}
	return f
}

func (p *paramReader) integer(key string) int {
	f := p.float(key)
	if f != math.Trunc(f) {
		p.fail("%s = %v is not an integer", key, f)
	}
	// Guard against a period too large to hold a window in memory.
	if f < 1 || f > 1<<20 {
		p.fail("%s = %v is out of range", key, f)
		return 1
	}
	return int(f)
}
