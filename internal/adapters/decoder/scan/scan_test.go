package scan_test

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/scan"
	"td-alerts/internal/adapters/decoder/stdjson"
	"td-alerts/internal/domain"
	"td-alerts/internal/flood"
	"td-alerts/internal/ports"
	"td-alerts/internal/race"
)

const (
	equity = `{"event":"price","symbol":"AAPL","currency":"USD","exchange":"NASDAQ","type":"Common Stock","timestamp":1592249566,"price":342.0157,"day_volume":27631112}`
	forex  = `{"event":"price","symbol":"XAU/USD","currency":"USD","currency_base":"Gold Spot","currency_quote":"US Dollar","type":"Physical Currency","timestamp":1647950462,"price":1925.18,"bid":1925.05,"ask":1925.32}`
)

var decoders = []struct {
	name string
	new  func(decoder.Options) ports.Decoder
}{{"scan", scan.New}, {"stdjson", stdjson.New}}

// FuzzScanMatchesStdjson has no exceptions: scan accepts exactly what stdjson does.
func FuzzScanMatchesStdjson(f *testing.F) {
	for _, msg := range []string{
		equity,
		forex,
		"[" + equity + "," + forex + "]",
		"[" + equity + `,{"event":"price"}]`,
		"[]",
		equity[:len(equity)-9],
		equity + "x",
		`{"event":"heartbeat","status":"ok"}`,
		`{"symbol":"","exchange":"NYSE","timestamp":1,"price":1}`,
		`{"price":1,"symbol":[],"event":"other"}`,
		`{"n":18446744073709551615,"price":-0,"timestamp":1592249566123,"symbol":"a"}`,
		" {\t\"price\" : 1e-05 ,\r\n\"timestamp\": 1592249566.1234567895, \"symbol\" :\"\\u0041\\/\\ud83d\\ude00\\ud83d\xff\" } ",
		`{"event":"price","symbol":"` + strings.Repeat("long", 5) + `","exchange":"X\\","timestamp":"15922495665e-1","price":"342.01","bid":null,"ask":123456789.01234567890}`,
		`{"symbol":"A","x":{"a":[1,{"b":"}\""}],"c":null},"timestamp":1,"price":9007199254740993,"pri\u0063e":0.1}`,
		`{"symbol":"A","x":[}],"timestamp":1,"price":1}`,
		`{"symbol":"A","x":tru,"y":01,"timestamp":1,"price":1e999}`,
		`{"symbol":"A","timestamp":99999999999,"price":1}`,
		`{"symbol":"A","timestamp":-0.0000000005,"price":1,"Price":2}`,
	} {
		f.Add([]byte(msg), true)
	}
	for _, timestamp := range timestamps {
		f.Add([]byte(`{"symbol":"A","price":1,"timestamp":`+timestamp.text+`}`), false)
	}
	for _, msg := range flood.Corpus(1, 200) {
		f.Add(msg, false)
		f.Add(bytes.ReplaceAll(bytes.ReplaceAll(msg, []byte(`":`), []byte(`": `)), []byte(`,"`), []byte(`, "`)), true)
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, msg, "", "\t"); err != nil {
			f.Fatal(err)
		}
		f.Add(pretty.Bytes(), true)
	}

	// Reused for all messages, as in the engine, to catch state that outlives one.
	scanners := map[bool]ports.Decoder{
		false: scan.New(decoder.Options{}),
		true:  scan.New(decoder.Options{KeyExchange: true}),
	}
	f.Fuzz(func(t *testing.T, msg []byte, keyExchange bool) {
		readBuffer := bytes.Clone(msg)
		got, gotErr := decodeAfterEarlierTick(scanners[keyExchange], readBuffer)
		for i := range readBuffer {
			readBuffer[i] = '#' // a tick must not point into the read buffer
		}
		want, wantErr := decodeAfterEarlierTick(stdjson.New(decoder.Options{KeyExchange: keyExchange}), msg)
		if (gotErr == nil) != (wantErr == nil) {
			t.Fatalf("scan error: %v\nstdjson error: %v", gotErr, wantErr)
		}
		if !slices.EqualFunc(got.Ticks, want.Ticks, identical) || !bytes.Equal(got.Long, want.Long) {
			t.Fatalf("scan:    %+v %q\nstdjson: %+v %q", got.Ticks, got.Long, want.Ticks, want.Long)
		}
		if gotErr != nil && (len(got.Ticks) != 1 || len(got.Long) != len(earlierSymbol)) {
			t.Fatalf("a failed message changed the batch: %+v", got)
		}
	})
}

const earlierSymbol = "EARLIER/LONG/SYMBOL"

func decodeAfterEarlierTick(d ports.Decoder, msg []byte) (*domain.Batch, error) {
	b := &domain.Batch{Ticks: make([]domain.Tick, 1)}
	b.SetSymbol(&b.Ticks[0], []byte(earlierSymbol))
	return b, d.Decode(b, msg)
}

func identical(a, b domain.Tick) bool {
	sameSign := func(x, y float64) bool { return math.Signbit(x) == math.Signbit(y) }
	return a == b && // no value is NaN, so only the sign of zero is left to compare
		sameSign(a.Price, b.Price) && sameSign(a.Bid, b.Bid) &&
		sameSign(a.Ask, b.Ask) && sameSign(a.DayVolume, b.DayVolume)
}

// timestamps are those of a feed in every form that decoders accept, and some that they do
// not, which have no time.
var timestamps = []struct {
	text string
	ns   int64
}{
	{`1592249566`, 1592249566e9},
	{`1592249566123`, 1592249566123e6},
	{`1592249566123456`, 1592249566123456e3},
	{`1592249566123456789`, 1592249566123456789},
	{`"1592249566"`, 1592249566e9},
	{`"1592249566123456"`, 1592249566123456e3},
	{`"1592249566123456789"`, 1592249566123456789},
	{`1592249566123.5`, 1592249566123500000},
	{`1592249566123456.7`, 1592249566123456700},
	{`1592249566123456788.5`, 1592249566123456789},
	{`1.592249566123456e15`, 1592249566123456e3},
	{`100000000001`, 100000000001e6}, // the smallest of each unit
	{`100000000000001`, 100000000000001e3},
	{`100000000000000001`, 100000000000000001},
	{`-100000000000000001`, 0}, // before 1970 only seconds
	{`9223372036854775807`, math.MaxInt64},
	{`9223372036854775808`, 0},

	{`"2020-06-15T19:32:46Z"`, 1592249566e9},
	{`"2020-06-15T21:32:46.123456789+02:00"`, 1592249566123456789},
	{`"2020-06-15T14:02:46.5-05:30"`, 1592249566500e6},
	{`"2020-06-15 19:32:46"`, 1592249566e9},
	{`"2020-06-15 19:32:46.25"`, 1592249566250e6},
	{`"2020-06-15 19:32"`, 0},
	{`"2020-06-15"`, 0},
	{`"2020-02-30 00:00:00"`, 0},
	{`"2020-06-15 19:32:46 EST"`, 0},
	{`"2020-06-15T19:32:46+24:00"`, 0},
	{`"2020-06-15T19:32:46+02:60"`, 0},
	{`"2020-06-15T19:32:46+0200"`, 0},
	{`"9999-06-15T19:32:46Z"`, 0}, // not in int64 nanoseconds
	{`"0001-06-15T19:32:46Z"`, 0},
	{`"yesterday"`, 0},
	{`""`, 0},
}

func TestTimestampForms(t *testing.T) {
	for _, d := range decoders {
		for _, tt := range timestamps {
			var b domain.Batch
			err := d.new(decoder.Options{}).Decode(&b, []byte(`{"symbol":"A","price":1,"timestamp":`+tt.text+`}`))
			if tt.ns == 0 {
				if err == nil {
					t.Errorf("%s: %s: no error, %d", d.name, tt.text, b.Ticks[0].TS)
				}
				continue
			}
			if err != nil || b.Ticks[0].TS != tt.ns {
				t.Errorf("%s: %s: %+v, %v, want %d", d.name, tt.text, b.Ticks, err, tt.ns)
			}
		}
	}
}

// TestDecodedValues pins what the fuzz target cannot see: both decoders being
// wrong in the same way.
func TestDecodedValues(t *testing.T) {
	const second = int64(1e9)
	const volume, quote = domain.FlagVolume, domain.FlagBid | domain.FlagAsk
	for _, tc := range []struct {
		msg, symbol string // symbol "": the message is an error
		want        domain.Tick
	}{
		{equity, "AAPL", domain.Tick{TS: 1592249566 * second, Price: 342.0157, DayVolume: 27631112, Flags: volume}},
		{forex, "XAU/USD", domain.Tick{TS: 1647950462 * second, Price: 1925.18, Bid: 1925.05, Ask: 1925.32, Flags: quote}},
		{
			`{"symbol":"btc\/usd","timestamp":"1592249566123","price":"1e-05","bid":null,"n":7}`, "BTC/USD",
			domain.Tick{TS: 1592249566123 * (second / 1000), Price: 0.00001, N: 7},
		},
		{`{"symbol":"A","timestamp":1592249566.1234567895,"price":2,"price":1,"Price":3}`, "A", domain.Tick{TS: 1592249566123456790, Price: 1}},
		{`{"symbol":"A","timestamp":99999999999,"price":1}`, "", domain.Tick{}},
		{`{"symbol":"A","timestamp":1,"price":1e999}`, "", domain.Tick{}},
		{`{"symbol":"A","timestamp":1,"price":null}`, "", domain.Tick{}},
		{`{"symbol":"","timestamp":1,"price":1}`, "", domain.Tick{}},
		{`{"symbol":"` + strings.Repeat("A", math.MaxUint16+1) + `","timestamp":1,"price":1}`, "", domain.Tick{}},
	} {
		for _, d := range decoders {
			var b domain.Batch
			err := d.new(decoder.Options{}).Decode(&b, []byte(tc.msg))
			if tc.symbol == "" {
				if err == nil {
					t.Errorf("%s: %.80s: no error", d.name, tc.msg)
				}
				continue
			}
			if err != nil || len(b.Ticks) != 1 {
				t.Errorf("%s: %s: %d ticks, error %v", d.name, tc.msg, len(b.Ticks), err)
				continue
			}
			b.SetSymbol(&tc.want, []byte(tc.symbol))
			if b.Ticks[0] != tc.want {
				t.Errorf("%s: %s:\ngot  %+v\nwant %+v", d.name, tc.msg, b.Ticks[0], tc.want)
			}
		}
	}
}

// The engine logs the errors, and a message may hold a key.
func TestErrorsDoNotQuoteTheMessage(t *testing.T) {
	const text, number = `"s3cret"`, `77889911e999`
	for _, msg := range []string{
		`s3cret`, text, `["s3cret"]`, `{"s3cret":1,"s3cret"}`, `{"event":` + number + `}`,
		`{"symbol":` + number + `,"timestamp":1,"price":1}`,
		`{"symbol":"A","exchange":` + number + `,"timestamp":1,"price":1}`,
		`{"symbol":"A","timestamp":` + text + `,"price":1}`, `{"symbol":"A","timestamp":` + number + `,"price":1}`,
		`{"symbol":"A","timestamp":1,"price":` + text + `}`, `{"symbol":"A","timestamp":1,"price":` + number + `}`,
		`{"symbol":"A","timestamp":1,"price":1,"bid":` + text + `}`,
		`{"symbol":"A","timestamp":1,"price":1,"n":` + text + `}`, `{"symbol":"A","timestamp":1,"price":1,"n":` + number + `}`,
	} {
		for _, d := range decoders {
			var b domain.Batch
			err := d.new(decoder.Options{KeyExchange: true}).Decode(&b, []byte(msg))
			if err == nil || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "77889911") {
				t.Errorf("%s: %s: error %v", d.name, msg, err)
			}
		}
	}
}

func TestExchangeSeparatesSymbols(t *testing.T) {
	const listings = `[{"symbol":"RY","exchange":"NYSE","timestamp":1,"price":98.41},` +
		`{"symbol":"RY","exchange":"TSX","timestamp":1,"price":133.27}]`
	for _, d := range decoders {
		for _, keyExchange := range []bool{false, true} {
			var b domain.Batch
			if err := d.new(decoder.Options{KeyExchange: keyExchange}).Decode(&b, []byte(listings)); err != nil || len(b.Ticks) != 2 {
				t.Fatalf("%s: %d ticks, error %v", d.name, len(b.Ticks), err)
			}
			if differ := b.Ticks[0].SymHash != b.Ticks[1].SymHash; differ != keyExchange {
				t.Errorf("%s: KeyExchange=%v: hashes differ: %v", d.name, keyExchange, differ)
			}
		}
	}
}

func TestScanDoesNotAllocate(t *testing.T) {
	if race.Enabled {
		t.Skip("the race detector allocates")
	}
	msgs := flood.Corpus(1, 1000)
	msgs = append(msgs, []byte(`{"symbol": "BTC\/USD", "exchange": "X", "timestamp": "1592249566.5", "price": "1.5"}`))
	for _, timestamp := range timestamps {
		if timestamp.ns != 0 {
			msgs = append(msgs, []byte(`{"symbol":"A","price":1,"timestamp":`+timestamp.text+`}`))
		}
	}
	b := domain.Batch{Ticks: make([]domain.Tick, 0, len(msgs))}
	d := scan.New(decoder.Options{KeyExchange: true})
	allocs := testing.AllocsPerRun(20, func() {
		b.Reset()
		for _, msg := range msgs {
			if err := d.Decode(&b, msg); err != nil {
				t.Fatalf("%s: %v", msg, err)
			}
		}
	})
	if allocs != 0 {
		t.Errorf("%v allocations per %d messages", allocs, len(msgs))
	}
}
