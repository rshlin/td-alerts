package tdstub

import (
	"encoding/binary"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"time"
)

// wsInstrument is an instrument resolved against the series that feeds it.
type wsInstrument struct {
	WSInstrument
	series *WSSeries
	factor float64 // 1 for a recorded series, deterministic for a synthesised one
}

func wsHash(sym string, n int64) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(sym))
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], uint64(n))
	_, _ = h.Write(b[:])
	return h.Sum64()
}

// resolveWSInstruments binds every instrument to a series. A symbol without its own
// series uses a recorded series of the same type (any, if none matches), chosen by
// the symbol's hash, scaled by a deterministic factor in [0.25, 2).
func resolveWSInstruments(src *WSSource) map[string]*wsInstrument {
	symbols := make([]string, 0, len(src.Series))
	for s := range src.Series {
		symbols = append(symbols, s)
	}
	sort.Strings(symbols)
	typeOf := map[string]string{}
	for _, in := range src.Instruments {
		typeOf[in.Symbol] = in.Type
	}
	out := make(map[string]*wsInstrument, len(src.Instruments))
	for _, in := range src.Instruments {
		ri := &wsInstrument{WSInstrument: in, factor: 1}
		if ri.CurrencyBase == "" {
			base, quote, ok := strings.Cut(in.Symbol, "/")
			if !ok {
				quote = "US Dollar"
			}
			ri.CurrencyBase, ri.CurrencyQuote = base, quote
		}
		if s, ok := src.Series[in.Symbol]; ok {
			ri.series = s
		} else {
			var same []string
			for _, s := range symbols {
				if typeOf[s] == in.Type {
					same = append(same, s)
				}
			}
			if len(same) == 0 {
				same = symbols
			}
			h := wsHash(in.Symbol, 0)
			ri.series = src.Series[same[h%uint64(len(same))]]
			ri.factor = 0.25 + float64((h>>16)%1750)/1000
		}
		out[in.Symbol] = ri
	}
	return out
}

// bar returns the series bar for the minute starting at raw (already unshifted):
// the bar itself, else the nearest earlier one, else the first.
func (s *WSSeries) bar(raw time.Time) WSBar {
	i := sort.Search(len(s.Bars), func(i int) bool { return s.Bars[i].Time.After(raw) })
	if i > 0 {
		i--
	}
	return s.Bars[i]
}

// lateDelay is how late the first tick of the minute starting at m arrives: up to maxD.
func lateDelay(sym string, m time.Time, maxD time.Duration) time.Duration {
	ms := maxD.Milliseconds() + 1
	return time.Duration(wsHash(sym, m.Unix())%uint64(ms)) * time.Millisecond
}

// tickAt returns the timestamp (start of a minute, unix seconds) and price of a tick
// of in emitted at the given moment. shift moves the recorded series to the present;
// maxLate is the largest delay of a new minute (a quarter of it for digital currencies).
func tickAt(in *wsInstrument, at time.Time, shift, maxLate time.Duration) (int64, float64) {
	if in.Type == "DIGITAL_CURRENCY" {
		maxLate /= 4
	}
	m := at.Truncate(time.Minute)
	if at.Sub(m) < lateDelay(in.Symbol, m, maxLate) {
		m = m.Add(-time.Minute) // the new minute has not reached the feed yet
	}
	b := in.series.bar(m.Add(-shift))
	f := float64(at.Sub(m)) / float64(time.Minute)
	f = math.Min(f, 1) // a minute's last ticks settle on its close, the value the REST bar carries
	noise := float64(wsHash(in.Symbol, at.UnixMilli()/250)%2001)/1000 - 1
	p := b.Open + (b.Close-b.Open)*f + noise*(b.High-b.Low)*0.3*(1-f)
	p = math.Max(b.Low, math.Min(b.High, p)) * in.factor
	scale := math.Pow10(in.series.Decimals)
	return m.Unix(), math.Round(p*scale) / scale
}

// closeTick is the closing tick of the minute starting at m: the close of that minute's bar, exactly as
// the REST half serves it.
func closeTick(in *wsInstrument, m time.Time, shift time.Duration) (int64, float64) {
	b := in.series.bar(m.Add(-shift))
	scale := math.Pow10(in.series.Decimals)
	return m.Unix(), math.Round(b.Close*in.factor*scale) / scale
}
