package tdload

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
)

// Rule is one rule to create: its owner and the request body of POST /users/{user}/rules.
type Rule struct {
	User  string
	Class string // "stream", "daily", "news" or "eval"
	Body  json.RawMessage
	Pairs int // (rule, symbol) pairs: the rule's symbol count
}

// Mix is the shape of the rule set.
type Mix struct {
	Users        int
	Stream       int // stream rules on the live symbols
	Levels       int // of them, single-symbol rules on a price level near the symbol's price at the start
	Daily        int // daily rules (indicators and fields) on the daily symbols
	News         int // news rules on the first daily symbols
	Eval         int // stream rules on EVAL: symbols
	DailySymbols int
	EvalSymbols  int
	Seed         uint64
}

// DefaultMix is the scenario of the brief: 500 users and 10 000 rules.
func DefaultMix() Mix {
	return Mix{Users: 500, Stream: 6000, Levels: 1500, Daily: 2500, News: 500, Eval: 1000, DailySymbols: 5000, EvalSymbols: 100, Seed: 7}
}

// Total is the number of rules.
func (m Mix) Total() int { return m.Stream + m.Daily + m.News + m.Eval }

// DailySymbol names the i-th daily symbol; the load stub serves every such symbol as AAPL.
func DailySymbol(i int) string { return fmt.Sprintf("D%04d", i) }

// EvalSymbol names the i-th EVAL: symbol.
func EvalSymbol(i int) string { return fmt.Sprintf("EVAL:L%03d", i) }

// Rules generates the rule set: equal mixes and prices give equal rules. Live rules spread over live;
// level rules cross a price within 0.1 % of prices[symbol] (a symbol without a price gets an indicator
// rule instead), so they fire whenever the price passes it, also before the indicators are ready.
// Daily rules cover every daily symbol (two per rule); news rules take one daily symbol each.
func Rules(m Mix, live []string, prices map[string]float64) []Rule {
	rng := rand.New(rand.NewPCG(m.Seed, m.Seed^0x7a))
	var out []Rule
	n := 0
	add := func(class string, symbols []string, cond string) {
		body, err := json.Marshal(struct {
			Name      string          `json:"name"`
			Symbols   []string        `json:"symbols"`
			Condition json.RawMessage `json:"condition"`
		}{fmt.Sprintf("%s-%d", class, n), symbols, json.RawMessage(cond)})
		if err != nil {
			panic(err) // the condition is generated here and always valid JSON
		}
		out = append(out, Rule{User: fmt.Sprintf("u%03d", n%m.Users), Class: class, Body: body, Pairs: len(symbols)})
		n++
	}
	for i := range m.Stream {
		if i < m.Levels {
			s := live[i%len(live)]
			if p := prices[s]; p > 0 {
				level := strconv.FormatFloat(p*(1+(rng.Float64()-0.5)*0.002), 'g', 8, 64)
				add("stream", []string{s}, `{"any":[{"left":{"price":{}},"op":"crosses_above","right":{"value":`+level+
					`}},{"left":{"price":{}},"op":"crosses_below","right":{"value":`+level+`}}]}`)
				continue
			}
		}
		k := 1 + rng.IntN(3)
		syms := make([]string, 0, k)
		for len(syms) < k {
			s := live[rng.IntN(len(live))]
			if !slices.Contains(syms, s) {
				syms = append(syms, s)
			}
		}
		add("stream", syms, streamCondition(rng, pickInterval(rng)))
	}
	for i := range m.Daily {
		syms := []string{DailySymbol((2 * i) % m.DailySymbols), DailySymbol((2*i + 1) % m.DailySymbols)}
		add("daily", syms, dailyCondition(i))
	}
	for i := range m.News {
		cond := `{"news":{}}`
		if i%2 == 1 {
			cond = `{"any":[{"news":{"max_age_hours":24}},{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"gt","right":{"value":101}}]}`
		}
		add("news", []string{DailySymbol(i % m.DailySymbols)}, cond)
	}
	for i := range m.Eval {
		add("eval", []string{EvalSymbol(i % m.EvalSymbols)}, streamCondition(rng, "1min"))
	}
	return out
}

// pickInterval favours 1min, whose indicators become ready within the run.
func pickInterval(rng *rand.Rand) string {
	switch r := rng.IntN(10); {
	case r < 6:
		return "1min"
	case r < 9:
		return "5min"
	default:
		return "1h"
	}
}

// leaves are comparisons (IV is the interval) that do not depend on the price level, so they fire on any symbol.
var leaves = []string{
	`{"left":{"price":{}},"op":"crosses_above","right":{"indicator":{"name":"sma","interval":"IV","time_period":5}}}`,
	`{"left":{"price":{}},"op":"crosses_below","right":{"indicator":{"name":"ema","interval":"IV","time_period":8}}}`,
	`{"left":{"indicator":{"name":"rsi","interval":"IV","time_period":7}},"op":"crosses_above","right":{"value":50}}`,
	`{"left":{"indicator":{"name":"rsi","interval":"IV","time_period":7}},"op":"lt","right":{"value":30}}`,
	`{"left":{"indicator":{"name":"macd","interval":"IV","fast_period":3,"slow_period":6,"signal_period":3,"output":"macd"}},"op":"crosses_above","right":{"indicator":{"name":"macd","interval":"IV","fast_period":3,"slow_period":6,"signal_period":3,"output":"macd_signal"}}}`,
	`{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"bbands","interval":"IV","time_period":10,"sd":2,"output":"upper_band"}}}`,
	`{"left":{"price":{}},"op":"lt","right":{"indicator":{"name":"bbands","interval":"IV","time_period":10,"sd":2,"output":"lower_band"}}}`,
	`{"left":{"indicator":{"name":"roc","interval":"IV","time_period":3}},"op":"crosses_above","right":{"value":0}}`,
	`{"left":{"price":{}},"op":"gt","right":{"value":0}}`,
}

func leaf(rng *rand.Rand, interval string) string {
	return strings.ReplaceAll(leaves[rng.IntN(len(leaves))], "IV", interval)
}

// streamCondition is a single comparison (30 %) or a nested all/any of two or three levels.
func streamCondition(rng *rand.Rand, interval string) string {
	switch r := rng.IntN(10); {
	case r < 3:
		return leaf(rng, interval)
	case r < 7:
		return fmt.Sprintf(`{"any":[%s,{"all":[%s,%s]}]}`, leaf(rng, interval), leaf(rng, interval), leaf(rng, interval))
	default:
		return fmt.Sprintf(`{"all":[%s,{"any":[%s,%s]}]}`, leaf(rng, interval), leaf(rng, interval), leaf(rng, interval))
	}
}

// dailyCondition uses only parameters the stub has recordings for.
func dailyCondition(i int) string {
	switch i % 5 {
	case 0:
		return `{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"lt","right":{"value":30}}`
	case 1:
		return `{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"sma","interval":"1day","time_period":20}}}`
	case 2:
		return `{"any":[{"left":{"indicator":{"name":"rsi","interval":"1day"}},"op":"gt","right":{"value":50}},{"left":{"price":{}},"op":"crosses_above","right":{"value":250}}]}`
	case 3:
		return `{"all":[{"left":{"field":"earnings.earnings.0.surprise_prc"},"op":"gt","right":{"value":0}},{"left":{"price":{}},"op":"gt","right":{"value":1}}]}`
	default:
		return `{"left":{"price":{}},"op":"gt","right":{"indicator":{"name":"ema","interval":"1day"}}}`
	}
}
