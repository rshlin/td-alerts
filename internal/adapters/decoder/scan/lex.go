package scan

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"td-alerts/internal/adapters/decoder"
)

// The functions below take the position of a token in b and return the position
// after it, or -1 if the token is malformed or its value is out of range.

// skipSpace is split so that the usual case, no space, is inlined.
func skipSpace(b []byte, i int) int {
	if i < len(b) && b[i] <= ' ' {
		return spaceEnd(b, i)
	}
	return i
}

func spaceEnd(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\n' || b[i] == '\r' || b[i] == '\t') {
		i++
	}
	return i
}

func hasAt(b []byte, i int, lit string) bool {
	return len(b)-i >= len(lit) && string(b[i:i+len(lit)]) == lit
}

// load8 returns the eight bytes at b[i], i <= len(b), as a little-endian word. Bytes
// past the end read as zero.
func load8(b []byte, i int) uint64 {
	if len(b)-i >= 8 {
		return binary.LittleEndian.Uint64(b[i:])
	}
	return loadTail(b, i)
}

func loadTail(b []byte, i int) (w uint64) {
	if len(b) >= 8 {
		return binary.LittleEndian.Uint64(b[len(b)-8:]) >> (8 * uint(8-(len(b)-i)))
	}
	for k, c := range b[i:] {
		w |= uint64(c) << (8 * k)
	}
	return w
}

// A word with every byte 1, and one with the top bit of every byte.
const (
	ones = 0x0101010101010101
	tops = 0x8080808080808080
)

// plainEnd returns the position of the first byte at or after i that is a quote, a
// backslash, a control character or not ASCII, or len(b).
func plainEnd(b []byte, i int) int {
	for ; len(b)-i >= 8; i += 8 {
		w := binary.LittleEndian.Uint64(b[i:])
		// A subtraction borrows only out of a byte that matches, so the lowest
		// marked byte is always a true match.
		hit := ((w ^ '"'*ones) - ones) | ((w ^ '\\'*ones) - ones) | (w - ' '*ones) | w
		if hit &= tops; hit != 0 {
			return i + bits.TrailingZeros64(hit)>>3
		}
	}
	for i < len(b) && b[i] != '"' && b[i] != '\\' && b[i] >= ' ' && b[i] < utf8.RuneSelf {
		i++
	}
	return i
}

// stringEnd expects the opening quote at b[i].
func stringEnd(b []byte, i int) int {
	i++
	for {
		i = plainEnd(b, i)
		switch {
		case i == len(b) || b[i] < ' ':
			return -1
		case b[i] == '"':
			return i + 1
		case b[i] != '\\':
			i++
		case hex4(b[i:]) >= 0:
			i += 6
		case len(b)-i >= 2 && strings.IndexByte(`"\/bfnrt`, b[i+1]) >= 0:
			i += 2
		default:
			return -1
		}
	}
}

// hex4 returns the value of the \uXXXX escape that b starts with, or -1.
func hex4(b []byte) rune {
	if len(b) < 6 || b[0] != '\\' || b[1] != 'u' {
		return -1
	}
	var r rune
	for _, c := range b[2:6] {
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c|0x20 && c|0x20 <= 'f':
			c = (c | 0x20) - 'a' + 10
		default:
			return -1
		}
		r = r<<4 | rune(c)
	}
	return r
}

// appendText appends the text of s, the inside of a string that stringEnd accepted.
// Like encoding/json it replaces invalid UTF-8 and lone surrogates with U+FFFD.
func appendText(dst, s []byte) []byte {
	for len(s) > 0 {
		if n := plainEnd(s, 0); n > 0 {
			dst = append(dst, s[:n]...)
			s = s[n:]
			continue
		}
		if s[0] != '\\' {
			r, size := utf8.DecodeRune(s)
			dst = utf8.AppendRune(dst, r)
			s = s[size:]
			continue
		}
		if r := hex4(s); r >= 0 {
			s = s[6:]
			if utf16.IsSurrogate(r) {
				r = utf16.DecodeRune(r, hex4(s))
				if r != utf8.RuneError {
					s = s[6:]
				}
			}
			dst = utf8.AppendRune(dst, r)
			continue
		}
		c := s[1]
		if k := strings.IndexByte("bfnrt", c); k >= 0 {
			c = "\b\f\n\r\t"[k]
		}
		dst = append(dst, c)
		s = s[2:]
	}
	return dst
}

var scale = [9]uint64{1, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8}

// leadingDigits returns the number n of decimal digits that the text in w starts
// with, 0 to 8, and their value. It does not branch on n, because the lengths of
// prices are unpredictable.
func leadingDigits(w uint64) (v uint64, n int) {
	w ^= '0' * ones
	// Marks bytes above 9. A carry comes only out of a marked byte, so the lowest
	// mark is true.
	hit := ((w + (0x80-10)*ones) | w) & tops
	n = bits.TrailingZeros64(hit) >> 3

	// Put the digits last, behind zeros, and add up neighbours: pairs, then all
	// four pairs in two multiplications.
	const pairs = 0x000000ff000000ff
	w <<= 8 * uint(8-n)
	w = w*10 + w>>8
	return ((w&pairs)*(100+1e6<<32) + (w>>16&pairs)*(1+1e4<<32)) >> 32, n
}

// scanDigits appends the decimal digits at b[i], if any, to m, which wraps around
// after 19 digits.
func scanDigits(b []byte, i int, m uint64) (uint64, int) {
	for {
		v, n := leadingDigits(load8(b, i))
		m = m*scale[n] + v
		i += n
		if n < 8 {
			return m, i
		}
	}
}

// scanNumber checks the JSON number at b[i]. If exact, its value is
// ±m / 10^frac; otherwise it has an exponent or too many digits for m.
func scanNumber(b []byte, i int) (m uint64, frac int, neg, exact bool, end int) {
	if i < len(b) && b[i] == '-' {
		neg = true
		i++
	}
	start := i
	m, digits := leadingDigits(load8(b, i))
	if i += digits; digits == 8 {
		m, i = scanDigits(b, i, m)
		digits = i - start
	}
	if digits == 0 || digits > 1 && b[start] == '0' {
		return 0, 0, false, false, -1
	}
	if i < len(b) && b[i] == '.' {
		i++
		start = i
		var v uint64
		v, frac = leadingDigits(load8(b, i))
		m = m*scale[frac] + v
		if i += frac; frac == 8 {
			m, i = scanDigits(b, i, m)
			frac = i - start
		}
		if frac == 0 {
			return 0, 0, false, false, -1
		}
	}
	exact = digits+frac <= 19 // 10^19 - 1 fits in 64 bits
	if i < len(b) && b[i]|0x20 == 'e' {
		exact = false
		i++
		if i < len(b) && (b[i] == '+' || b[i] == '-') {
			i++
		}
		start = i
		if _, i = scanDigits(b, i, 0); i == start {
			return 0, 0, false, false, -1
		}
	}
	return m, frac, neg, exact, i
}

// pow10 covers the at most 18 fraction digits of an exact number. A float64 holds
// these powers exactly.
var pow10 = [19]float64{
	1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9,
	1e10, 1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18,
}

func parseFloat(b []byte, i int) (f float64, end int) {
	m, frac, neg, exact, end := scanNumber(b, i)
	if end < 0 {
		return 0, -1
	}
	if !exact || m > 1<<53 {
		f, err := strconv.ParseFloat(view(b[i:end]), 64)
		if err != nil {
			return 0, -1
		}
		return f, end
	}
	// Both operands are exact, so the one rounding gives the nearest float64.
	f = float64(m) / pow10[frac]
	if neg {
		f = -f
	}
	return f, end
}

func parseUint(b []byte, i int) (n uint64, end int) {
	n, frac, neg, exact, end := scanNumber(b, i)
	if end < 0 || neg || frac != 0 {
		return 0, -1
	}
	if !exact {
		var err error
		if n, err = strconv.ParseUint(view(b[i:end]), 10, 64); err != nil {
			return 0, -1
		}
	}
	return n, end
}

// view is b as a string for strconv, which does not keep its argument. b must not
// change while the string is in use.
func view(b []byte) string { return unsafe.String(unsafe.SliceData(b), len(b)) }

func parseNanos(b []byte, i int) (ns int64, end int) {
	m, frac, neg, exact, end := scanNumber(b, i)
	if end < 0 {
		return 0, -1
	}
	if !exact || frac != 0 {
		return decimalNanos(b, i, end)
	}
	unit := uint64(1e9)
	if m > decoder.MaxSeconds && !neg {
		switch {
		case m > decoder.MaxMicros:
			unit = 1
		case m > decoder.MaxMillis:
			unit = 1e3
		default:
			unit = 1e6
		}
	}
	if m > math.MaxInt64/unit {
		return 0, -1
	}
	ns = int64(m * unit)
	if neg {
		ns = -ns
	}
	return ns, end
}

// decimalNanos is parseNanos for the valid number b[i:end] with a fraction or an
// exponent. It works on the digits, because a float64 cannot hold a present-day
// timestamp to the nanosecond.
func decimalNanos(b []byte, i, end int) (int64, int) {
	neg := b[i] == '-'
	if neg {
		i++
	}
	digits, exp := b[i:end], 0
	if e := bytes.IndexAny(digits, "eE"); e >= 0 {
		exp = saturatedExponent(digits[e+1:])
		digits = digits[:e]
	}
	point := bytes.IndexByte(digits, '.')
	if point < 0 {
		point = len(digits)
	}
	point += exp
	for len(digits) > 0 && (digits[0] == '0' || digits[0] == '.') {
		if digits[0] == '0' {
			point--
		}
		digits = digits[1:]
	}
	if len(digits) == 0 {
		return 0, end
	}

	// The value is now 0.DIGITS * 10^point, and the first digit is not zero.
	shift := point + 9
	if !neg {
		magnitude := point // of the least power of ten that is not below the value
		if digits[0] == '1' && !bytes.ContainsAny(digits[1:], "123456789") {
			magnitude--
		}
		switch {
		case magnitude > 17: // above decoder.MaxMicros
			shift = point
		case magnitude > 14:
			shift = point + 3
		case magnitude > 11:
			shift = point + 6
		}
	}
	if shift < 0 {
		return 0, end
	}
	if shift > 19 {
		return 0, -1
	}
	var ns uint64
	for _, c := range digits {
		if c == '.' {
			continue
		}
		if shift == 0 {
			if c >= '5' {
				ns++
			}
			break
		}
		ns = ns*10 + uint64(c-'0')
		shift--
	}
	for ; shift > 0; shift-- {
		ns *= 10
	}
	switch {
	case neg && ns <= 1<<63:
		return -int64(ns), end
	case !neg && ns <= math.MaxInt64:
		return int64(ns), end
	}
	return 0, -1
}

// saturatedExponent stops counting far beyond any exponent that matters.
func saturatedExponent(s []byte) int {
	neg := s[0] == '-'
	if neg || s[0] == '+' {
		s = s[1:]
	}
	exp := 0
	for _, c := range s {
		exp = min(exp*10+int(c-'0'), 1<<40)
	}
	if neg {
		return -exp
	}
	return exp
}
