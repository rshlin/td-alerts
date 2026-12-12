package tdstub

import (
	"strconv"
	"strings"
	"time"
)

// visibleRows returns the rows of a series that the API would serve when the recorded clock reads rec,
// newest first. Intraday rows appear only once published (1min: 20-56 s after the close). An intraday
// time series bar that is not complete yet is rebuilt from the 1min bars published so far, so a still
// open 5min or 1h bar never carries a future close. Intraday indicator rows of such bars are left out.
// Daily and longer series are served as recorded.
func (sm *Samples) visibleRows(se *series, rec time.Time) []Row {
	if !se.intraday {
		return se.rows
	}
	minutes := sm.series[seriesKey{endpoint: "time_series", symbol: se.key.symbol, interval: "1min"}]
	out := make([]Row, 0, len(se.rows))
	for _, r := range se.rows {
		if r.T.After(rec) {
			continue
		}
		if !PublishedAt(se.key.symbol, r.T, se.step).After(rec) {
			out = append(out, r)
			continue
		}
		if se.key.endpoint != "time_series" || se.step == time.Minute || minutes == nil {
			continue
		}
		if agg, ok := aggregate(minutes, r.T, se.step, rec); ok {
			out = append(out, agg)
		}
	}
	return out
}

// aggregate builds the bar [start, start+step) from the 1min bars published by rec.
func aggregate(minutes *series, start time.Time, step time.Duration, rec time.Time) (Row, bool) {
	var open, high, low, closeP string
	var hi, lo float64
	n := 0
	for m := start; m.Before(start.Add(step)); m = m.Add(time.Minute) {
		i, ok := minutes.byTime[m]
		if !ok || PublishedAt(minutes.key.symbol, m, time.Minute).After(rec) {
			continue
		}
		o, h, l, c := ohlc(minutes.rows[i].Raw)
		hf, _ := strconv.ParseFloat(h, 64)
		lf, _ := strconv.ParseFloat(l, 64)
		if n == 0 {
			open, high, low, hi, lo = o, h, l, hf, lf
		}
		if hf > hi {
			high, hi = h, hf
		}
		if lf < lo {
			low, lo = l, lf
		}
		closeP = c
		n++
	}
	if n == 0 {
		return Row{}, false
	}
	raw := rowPrefix + start.Format(dateTimeLayout) + `","open":"` + open + `","high":"` + high +
		`","low":"` + low + `","close":"` + closeP + `"}`
	return Row{T: start, Raw: raw}, true
}

// ohlc extracts the four price strings from a recorded minute row.
func ohlc(raw string) (o, h, l, c string) {
	field := func(name string) string {
		_, rest, ok := strings.Cut(raw, `"`+name+`":"`)
		if !ok {
			return ""
		}
		v, _, _ := strings.Cut(rest, `"`)
		return v
	}
	return field("open"), field("high"), field("low"), field("close")
}

// withholdNewest returns the recorded clock moved back to just before the publication of the n-th newest
// 1min bar published by rec, so that those n bars (and every bar built on them) are not served yet.
func (sm *Samples) withholdNewest(symbol string, rec time.Time, n int) time.Time {
	minutes := sm.series[seriesKey{endpoint: "time_series", symbol: symbol, interval: "1min"}]
	if minutes == nil {
		return rec
	}
	for _, r := range minutes.rows {
		at := PublishedAt(symbol, r.T, time.Minute)
		if at.After(rec) {
			continue
		}
		if n--; n == 0 {
			return at.Add(-time.Nanosecond)
		}
	}
	return rec
}
