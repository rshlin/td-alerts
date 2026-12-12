// Package flood produces synthetic feed traffic.
package flood

import (
	"fmt"
	"math"
	"math/rand/v2"
)

type instrument struct {
	symbol, fields string // fields: everything between symbol and timestamp
	price          float64
	decimals       int
	quoted         bool // sends bid and ask; otherwise day_volume
}

var instruments = []instrument{
	{"AAPL", `"currency":"USD","exchange":"NASDAQ","type":"Common Stock"`, 342.0157, 4, false},
	{"RY", `"currency":"USD","exchange":"NYSE","type":"Common Stock"`, 98.41, 2, false},
	{"RY", `"currency":"CAD","exchange":"TSX","type":"Common Stock"`, 133.27, 2, false},
	{"BRK.A", `"currency":"USD","exchange":"NYSE","type":"Common Stock"`, 612350.5, 2, false},
	{"ABQQ", `"currency":"USD","exchange":"OTC","type":"Common Stock"`, 0.0021, 6, false},
	{"EUR/USD", `"currency":"USD","currency_base":"Euro","currency_quote":"US Dollar","type":"Physical Currency"`, 1.08345, 5, true},
	{"USD/JPY", `"currency":"JPY","currency_base":"US Dollar","currency_quote":"Japanese Yen","type":"Physical Currency"`, 151.238, 3, true},
	{"XAU/USD", `"currency":"USD","currency_base":"Gold Spot","currency_quote":"US Dollar","type":"Physical Currency"`, 1925.18, 2, true},
	{"BTC/USD", `"currency":"USD","currency_base":"Bitcoin","currency_quote":"US Dollar","exchange":"Coinbase Pro","type":"Digital Currency"`, 67213.42, 2, true},
	{"SHIB/USD", `"currency":"USD","currency_base":"Shiba Inu","currency_quote":"US Dollar","exchange":"Binance","type":"Digital Currency"`, 2.417e-05, 8, true},
}

const (
	heartbeat       = `{"event":"heartbeat","status":"ok"}`
	subscribeStatus = `{"event":"subscribe-status","status":"ok","success":[` +
		`{"symbol":"AAPL","exchange":"NASDAQ","country":"United States","type":"Common Stock"},` +
		`{"symbol":"EUR/USD","exchange":"","country":"","type":"Physical Currency"}],"fails":null}`
)

// Corpus returns n messages as Twelve Data documents them: mostly prices, with one
// heartbeat and one subscribe-status in every hundred. Equal arguments give equal
// messages.
func Corpus(seed uint64, n int) [][]byte {
	rng := rand.New(rand.NewPCG(seed, 0))
	number := func(v float64, decimals int) string {
		// About one price in twenty has an exponent, as some serialisers write them.
		if rng.IntN(20) == 0 {
			return fmt.Sprintf("%.*e", 5, v)
		}
		return fmt.Sprintf("%.*f", decimals, v)
	}

	msgs := make([][]byte, n)
	for i := range msgs {
		switch i % 100 {
		case 1:
			msgs[i] = []byte(subscribeStatus)
			continue
		case 99:
			msgs[i] = []byte(heartbeat)
			continue
		}
		in := instruments[rng.IntN(len(instruments))]
		price := in.price * (1 + rng.NormFloat64()/100)
		msg := fmt.Appendf(nil, `{"event":"price","symbol":"%s",%s,"timestamp":%d,"price":%s`,
			in.symbol, in.fields, 1592249566+i/50, number(price, in.decimals))
		if in.quoted {
			spread := math.Pow10(-in.decimals) * float64(1+rng.IntN(20))
			msg = fmt.Appendf(msg, `,"bid":%s,"ask":%s}`,
				number(price-spread, in.decimals), number(price+spread, in.decimals))
		} else {
			msg = fmt.Appendf(msg, `,"day_volume":%d}`, rng.IntN(50_000_000))
		}
		msgs[i] = msg
	}
	return msgs
}
