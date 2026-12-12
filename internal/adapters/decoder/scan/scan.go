// Package scan decodes the feed without allocating. It accepts exactly the messages
// that stdjson accepts and gives the same ticks.
package scan

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/domain"
	"td-alerts/internal/ports"
)

// Errors are fixed values, so that returning one does not allocate. Only a number that
// strconv finds out of range and a text that is no time allocate, inside strconv and time.
var (
	errSyntax = errors.New("scan: invalid JSON or not an object")
	errEvent  = errors.New("scan: event is not a string")
	errSymbol = errors.New("scan: symbol or exchange is missing, not a string, empty or too long")
	errTime   = errors.New("scan: timestamp is missing, not a time or out of range")
	errNumber = errors.New("scan: price is missing, or a number is malformed or out of range")
)

type scanDecoder struct {
	keyExchange bool
	buf         []byte // text of the string being interpreted
	validated   bool   // json.Valid has accepted the current message
}

// New returns a decoder for one goroutine.
func New(opts decoder.Options) ports.Decoder {
	return &scanDecoder{keyExchange: opts.KeyExchange}
}

func (d *scanDecoder) Decode(dst *domain.Batch, msg []byte) error {
	ticks, long := len(dst.Ticks), len(dst.Long)
	d.validated = false
	if err := d.message(dst, msg); err != nil {
		dst.Ticks, dst.Long = dst.Ticks[:ticks], dst.Long[:long]
		return err
	}
	return nil
}

func (d *scanDecoder) message(dst *domain.Batch, msg []byte) (err error) {
	i := skipSpace(msg, 0)
	if !hasAt(msg, i, "[") {
		i, err = d.object(dst, msg, i)
	} else if i = skipSpace(msg, i+1); hasAt(msg, i, "]") {
		i++
	} else {
		for more := true; more && err == nil; {
			if i, err = d.object(dst, msg, skipSpace(msg, i)); err == nil {
				i, more, err = next(msg, i, ']')
			}
		}
	}
	if err == nil && skipSpace(msg, i) != len(msg) {
		return errSyntax
	}
	return err
}

// next steps over the comma or the closing bracket that follows an element.
func next(msg []byte, i int, closing byte) (end int, more bool, err error) {
	i = skipSpace(msg, i)
	if i == len(msg) || msg[i] != ',' && msg[i] != closing {
		return i, false, errSyntax
	}
	return i + 1, msg[i] == ',', nil
}

func (d *scanDecoder) object(dst *domain.Batch, msg []byte, i int) (end int, err error) {
	if end := d.plain(dst, msg, i); end >= 0 {
		return end, nil
	}
	return d.general(dst, msg, i)
}

// The first eight bytes of each key, quotes included, as a little-endian word, and the
// bytes that must follow them. Keys shorter than eight are compared under a mask.
const (
	wordEvent     = '"' | 'e'<<8 | 'v'<<16 | 'e'<<24 | 'n'<<32 | 't'<<40 | '"'<<48
	wordSymbol    = '"' | 's'<<8 | 'y'<<16 | 'm'<<24 | 'b'<<32 | 'o'<<40 | 'l'<<48 | '"'<<56
	wordCurrency  = '"' | 'c'<<8 | 'u'<<16 | 'r'<<24 | 'r'<<32 | 'e'<<40 | 'n'<<48 | 'c'<<56
	wordExchange  = '"' | 'e'<<8 | 'x'<<16 | 'c'<<24 | 'h'<<32 | 'a'<<40 | 'n'<<48 | 'g'<<56
	wordType      = '"' | 't'<<8 | 'y'<<16 | 'p'<<24 | 'e'<<32 | '"'<<40
	wordTimestamp = '"' | 't'<<8 | 'i'<<16 | 'm'<<24 | 'e'<<32 | 's'<<40 | 't'<<48 | 'a'<<56
	wordPrice     = '"' | 'p'<<8 | 'r'<<16 | 'i'<<24 | 'c'<<32 | 'e'<<40 | '"'<<48
	wordVolume    = '"' | 'd'<<8 | 'a'<<16 | 'y'<<24 | '_'<<32 | 'v'<<40 | 'o'<<48 | 'l'<<56
	wordBid       = '"' | 'b'<<8 | 'i'<<16 | 'd'<<24 | '"'<<32
	wordAsk       = '"' | 'a'<<8 | 's'<<16 | 'k'<<24 | '"'<<32
	wordN         = '"' | 'n'<<8 | '"'<<16

	restCurrency  = 'y' | '"'<<8
	restBase      = 'y' | '_'<<8 | 'b'<<16 | 'a'<<24 | 's'<<32 | 'e'<<40 | '"'<<48
	restQuote     = 'y' | '_'<<8 | 'q'<<16 | 'u'<<24 | 'o'<<32 | 't'<<40 | 'e'<<48 | '"'<<56
	restExchange  = 'e' | '"'<<8
	restTimestamp = 'm' | 'p'<<8 | '"'<<16
	restVolume    = 'u' | 'm'<<8 | 'e'<<16 | '"'<<24

	mask2, mask3, mask4 = 1<<16 - 1, 1<<24 - 1, 1<<32 - 1
	mask5, mask6, mask7 = 1<<40 - 1, 1<<48 - 1, 1<<56 - 1
)

// plain decodes a price object that has only documented keys, in any order, and no
// escapes, nulls or quoted numbers. It returns -1 for everything else, errors
// included, and then has not changed dst.
func (d *scanDecoder) plain(dst *domain.Batch, msg []byte, i int) (end int) {
	const gotTime, gotPrice = 1, 2
	if !hasAt(msg, i, "{") {
		return -1
	}
	var t domain.Tick
	var symbol, exchange []byte
	got := 0
	i++
	for {
		i = skipSpace(msg, i)
		word := load8(msg, i)
		switch word { // no key contains a zero byte, so a match lies inside msg
		case wordSymbol:
			start := valueAt(msg, i+8)
			if i = plainStringEnd(msg, start); i < 0 {
				return -1
			}
			symbol = msg[start+1 : i-1]
		case wordExchange:
			if load8(msg, i+8)&mask2 != restExchange {
				return -1
			}
			start := valueAt(msg, i+10)
			if i = plainStringEnd(msg, start); i < 0 {
				return -1
			}
			exchange = msg[start+1 : i-1]
		case wordCurrency:
			switch rest := load8(msg, i+8); {
			case rest&mask2 == restCurrency:
				i += 10
			case rest&mask7 == restBase:
				i += 15
			case rest == restQuote:
				i += 16
			default:
				return -1
			}
			i = plainStringEnd(msg, valueAt(msg, i))
		case wordTimestamp:
			if load8(msg, i+8)&mask3 != restTimestamp {
				return -1
			}
			t.TS, i = parseNanos(msg, valueAt(msg, i+11))
			got |= gotTime
		case wordVolume:
			if load8(msg, i+8)&mask4 != restVolume {
				return -1
			}
			t.DayVolume, i = parseFloat(msg, valueAt(msg, i+12))
			t.Flags |= domain.FlagVolume
		default:
			switch {
			case word&mask7 == wordEvent:
				if i = valueAt(msg, i+7); load8(msg, i)&mask7 != wordPrice {
					return -1
				}
				i += 7
			case word&mask7 == wordPrice:
				t.Price, i = parseFloat(msg, valueAt(msg, i+7))
				got |= gotPrice
			case word&mask6 == wordType:
				i = plainStringEnd(msg, valueAt(msg, i+6))
			case word&mask5 == wordBid:
				t.Bid, i = parseFloat(msg, valueAt(msg, i+5))
				t.Flags |= domain.FlagBid
			case word&mask5 == wordAsk:
				t.Ask, i = parseFloat(msg, valueAt(msg, i+5))
				t.Flags |= domain.FlagAsk
			case word&mask3 == wordN:
				t.N, i = parseUint(msg, valueAt(msg, i+3))
			default:
				return -1
			}
		}
		if i < 0 {
			return -1
		}
		if i = skipSpace(msg, i); i == len(msg) {
			return -1
		}
		if msg[i] == ',' {
			i++
			continue
		}
		if msg[i] != '}' || got != gotTime|gotPrice || len(symbol) == 0 {
			return -1
		}
		break
	}
	if d.keyExchange && len(exchange) > 0 {
		d.buf = append(d.buf[:0], symbol...)
		d.buf = append(d.buf, ':')
		d.buf = append(d.buf, exchange...)
		symbol = d.buf
	}
	if !add(dst, &t, symbol) {
		return -1
	}
	return i + 1
}

// valueAt returns the position of the value after the colon expected at msg[i]. Without
// a colon it returns len(msg), where no value can be parsed.
func valueAt(msg []byte, i int) int {
	if i == len(msg) || msg[i] != ':' {
		return len(msg)
	}
	return skipSpace(msg, i+1)
}

// plainStringEnd returns the position after the string at msg[i], or -1 if there is no
// string or it has bytes that need decoding or checking.
func plainStringEnd(msg []byte, i int) int {
	if i == len(msg) || msg[i] != '"' {
		return -1
	}
	if i = plainEnd(msg, i+1); i == len(msg) || msg[i] != '"' {
		return -1
	}
	return i + 1
}

func add(dst *domain.Batch, t *domain.Tick, symbol []byte) bool {
	if len(symbol) > math.MaxUint16 {
		return false
	}
	dst.Ticks = append(dst.Ticks, *t)
	dst.SetSymbol(&dst.Ticks[len(dst.Ticks)-1], symbol)
	return true
}

const (
	keyEvent = iota
	keySymbol
	keyExchange
	keyTimestamp
	keyPrice
	keyBid
	keyAsk
	keyVolume
	keyN
	keyCount
)

func keyIndex(key []byte) int {
	switch string(key) {
	case "event":
		return keyEvent
	case "symbol":
		return keySymbol
	case "exchange":
		return keyExchange
	case "timestamp":
		return keyTimestamp
	case "price":
		return keyPrice
	case "bid":
		return keyBid
	case "ask":
		return keyAsk
	case "day_volume":
		return keyVolume
	case "n":
		return keyN
	}
	return -1
}

// general decodes any object. It finds the last value of every known key first and
// interprets them afterwards, because event may come last.
func (d *scanDecoder) general(dst *domain.Batch, msg []byte, i int) (end int, err error) {
	if !hasAt(msg, i, "{") {
		return i, errSyntax
	}
	var fields [keyCount][]byte // nil: absent or null
	i++
	for more := true; more; {
		i = skipSpace(msg, i)
		if !hasAt(msg, i, `"`) { // an empty object too: it lacks the required keys
			return i, errSyntax
		}
		end := stringEnd(msg, i)
		if end < 0 {
			return i, errSyntax
		}
		key := msg[i+1 : end-1]
		if bytes.IndexByte(key, '\\') >= 0 {
			d.buf = appendText(d.buf[:0], key)
			key = d.buf
		}
		if i = skipSpace(msg, end); !hasAt(msg, i, ":") {
			return i, errSyntax
		}
		i = skipSpace(msg, i+1)
		if end = d.valueEnd(msg, i); end < 0 {
			return i, errSyntax
		}
		if k := keyIndex(key); k >= 0 {
			fields[k] = msg[i:end]
			if msg[i] == 'n' {
				fields[k] = nil
			}
		}
		if i, more, err = next(msg, end, '}'); err != nil {
			return i, err
		}
	}
	return i, d.interpret(dst, &fields)
}

func (d *scanDecoder) valueEnd(msg []byte, i int) int {
	if i == len(msg) {
		return -1
	}
	switch msg[i] {
	case '"':
		return stringEnd(msg, i)
	case '{', '[':
		return d.nestedEnd(msg, i)
	case 't', 'n':
		if hasAt(msg, i, "true") || hasAt(msg, i, "null") {
			return i + 4
		}
		return -1
	case 'f':
		if hasAt(msg, i, "false") {
			return i + 5
		}
		return -1
	}
	_, _, _, _, end := scanNumber(msg, i)
	return end
}

// nestedEnd has encoding/json check the whole message, once, so that it needs only
// to count brackets. Prices have no nested values.
func (d *scanDecoder) nestedEnd(msg []byte, i int) int {
	if !d.validated && !json.Valid(msg) {
		return -1
	}
	d.validated = true
	depth := 0
	for {
		switch msg[i] {
		case '"':
			i = stringEnd(msg, i)
			continue
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
		i++
		if depth == 0 {
			return i
		}
	}
}

func (d *scanDecoder) interpret(dst *domain.Batch, fields *[keyCount][]byte) error {
	if raw := fields[keyEvent]; raw != nil {
		if raw[0] != '"' {
			return errEvent
		}
		d.buf = appendText(d.buf[:0], raw[1:len(raw)-1])
		if string(d.buf) != "price" {
			return nil
		}
	}

	var t domain.Tick
	var end int
	raw := d.unquote(fields[keyTimestamp])
	if t.TS, end = parseNanos(raw, 0); end != len(raw) {
		isText := len(raw) > 0 && fields[keyTimestamp][0] == '"'
		if !isText {
			return errTime
		}
		var ok bool
		if t.TS, ok = decoder.ParseTime(view(raw)); !ok {
			return errTime
		}
	}
	for _, f := range [...]struct {
		key  int
		dst  *float64
		flag uint8
	}{
		{keyPrice, &t.Price, 0},
		{keyBid, &t.Bid, domain.FlagBid},
		{keyAsk, &t.Ask, domain.FlagAsk},
		{keyVolume, &t.DayVolume, domain.FlagVolume},
	} {
		if fields[f.key] == nil && f.key != keyPrice {
			continue
		}
		raw := d.unquote(fields[f.key])
		if *f.dst, end = parseFloat(raw, 0); end != len(raw) {
			return errNumber
		}
		t.Flags |= f.flag
	}
	if raw := fields[keyN]; raw != nil {
		if t.N, end = parseUint(raw, 0); end != len(raw) {
			return errNumber
		}
	}

	raw = fields[keySymbol]
	if raw == nil || raw[0] != '"' {
		return errSymbol
	}
	d.buf = appendText(d.buf[:0], raw[1:len(raw)-1])
	if len(d.buf) == 0 {
		return errSymbol
	}
	if raw = fields[keyExchange]; d.keyExchange && raw != nil {
		if raw[0] != '"' {
			return errSymbol
		}
		if len(raw) > len(`""`) {
			d.buf = append(d.buf, ':')
			d.buf = appendText(d.buf, raw[1:len(raw)-1])
		}
	}
	if !add(dst, &t, d.buf) {
		return errSymbol
	}
	return nil
}

// unquote returns the text of a string and any other value as it is. The result is
// valid until d.buf is used again.
func (d *scanDecoder) unquote(raw []byte) []byte {
	if len(raw) == 0 || raw[0] != '"' {
		return raw
	}
	d.buf = appendText(d.buf[:0], raw[1:len(raw)-1])
	return d.buf
}
