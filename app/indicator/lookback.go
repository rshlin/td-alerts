package indicator

import (
	"math"
	"sort"
	"strings"
)

// MaxBars is the most closed candles the engine keeps per series and the most
// rows the API serves in one /time_series or indicator answer.
const MaxBars = 5000

// Lookback is the number of closed candles an indicator needs: its largest
// period parameter, and slow_period + signal_period for macd.
func Lookback(name string, params map[string]any) int {
	_, n := LookbackParam(name, params)
	return n
}

// LookbackParam returns Lookback and the parameter that sets it ("" without
// period parameters). Values beyond math.MaxInt32 are clamped, so a huge period
// stays a large positive number.
func LookbackParam(name string, params map[string]any) (string, int) {
	num := func(k string) float64 {
		switch v := params[k].(type) {
		case float64:
			return v
		case int:
			return float64(v)
		}
		return 0
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		if strings.Contains(k, "period") {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	param, most := "", 0.0
	for _, k := range keys {
		if v := num(k); v > most {
			param, most = k, v
		}
	}
	if name == "macd" {
		if v := num("slow_period") + num("signal_period"); v > most {
			param, most = "slow_period", v
		}
	}
	return param, int(min(most, math.MaxInt32))
}
