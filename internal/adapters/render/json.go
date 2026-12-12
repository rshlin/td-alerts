// Package render turns firings into JSON.
package render

import (
	"strconv"
	"unicode/utf8"

	"td-alerts/internal/domain"
)

var (
	kindNames = [...]string{
		domain.KindLast:      "last",
		domain.KindPctChange: "pct_change",
		domain.KindSMA:       "sma",
		domain.KindEMA:       "ema",
		domain.KindVolumeSum: "volume_sum",
	}
	baseNames = [...]string{
		domain.BaseMin:   "min",
		domain.BaseMax:   "max",
		domain.BaseFirst: "first",
		domain.BaseExact: "exact",
	}
	opNames = [...]string{
		domain.Diff:  "diff",
		domain.Ratio: "ratio",
	}
	modeNames = [...]string{
		domain.CrossAny:  "crosses",
		domain.CrossUp:   "crosses_up",
		domain.CrossDown: "crosses_down",
		domain.IsAbove:   "is_above",
		domain.IsBelow:   "is_below",
	}
)

type jsonRenderer struct{}

// New returns a renderer whose payloads are JSON objects without the closing
// brace: the firing log adds its own fields and closes them.
func New() domain.Renderer { return jsonRenderer{} }

func (jsonRenderer) RulePrefix(dst []byte, r *domain.Rule, symbol string) []byte {
	dst = appendString(append(dst, `{"rule_id":`...), r.ID)
	dst = appendString(append(dst, `,"owner":`...), r.Owner)
	dst = appendString(append(dst, `,"symbol":`...), symbol)
	dst = appendSeries(append(dst, `,"series":`...), r.Series)
	if p := r.Pair; p != nil {
		dst = append(append(dst, `,"pair":{"op":"`...), opNames[p.Op]...)
		dst = appendString(append(dst, `","symbol":`...), p.OtherSymbol)
		dst = append(appendSeries(append(dst, `,"series":`...), p.Other), '}')
	}
	dst = append(append(dst, `,"mode":"`...), modeNames[r.Mode]...)
	return appendFloat(append(dst, `","level":`...), r.Level)
}

func (jsonRenderer) TickTail(dst []byte, t *domain.Tick, symbol string) []byte {
	dst = appendFloat(append(dst, `,"price":`...), t.Price)
	dst = strconv.AppendInt(append(dst, `,"tick_ts":`...), t.TS, 10)
	dst = strconv.AppendInt(append(dst, `,"recv_ns":`...), t.Recv, 10)
	dst = strconv.AppendUint(append(dst, `,"n":`...), t.N, 10)
	if symbol != "" {
		dst = appendString(append(dst, `,"tick_symbol":`...), symbol)
	}
	return dst
}

func (jsonRenderer) Firing(dst, prefix, tail []byte, up bool, fireNo uint64, value float64, hasValue bool) []byte {
	dst = append(append(dst, prefix...), tail...)
	if up {
		dst = append(dst, `,"dir":"up","fire_no":`...)
	} else {
		dst = append(dst, `,"dir":"down","fire_no":`...)
	}
	dst = strconv.AppendUint(dst, fireNo, 10)
	if hasValue {
		dst = appendFloat(append(dst, `,"value":`...), value)
	}
	return dst
}

func appendSeries(dst []byte, s domain.SeriesSpec) []byte {
	dst = append(append(dst, `{"kind":"`...), kindNames[s.Kind]...)
	dst = append(dst, '"')
	switch s.Kind {
	case domain.KindSMA, domain.KindEMA:
		dst = strconv.AppendInt(append(dst, `,"n":`...), int64(s.N), 10)
	case domain.KindPctChange, domain.KindVolumeSum:
		dst = strconv.AppendInt(append(dst, `,"window_ms":`...), s.Window/1e6, 10)
	}
	if s.Kind == domain.KindPctChange {
		dst = append(append(dst, `,"base":"`...), baseNames[s.Base]...)
		dst = append(dst, '"')
	}
	return append(dst, '}')
}

func appendFloat(dst []byte, v float64) []byte {
	return strconv.AppendFloat(dst, v, 'f', -1, 64)
}

// appendString does not allocate, unlike encoding/json: a wildcard rule's prefix is
// built when it first fires. Invalid UTF-8 becomes U+FFFD.
func appendString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			dst = append(dst, '\\', byte(r))
		case r < 0x20:
			dst = append(dst, '\\', 'u', '0', '0', hex[r>>4], hex[r&0xf])
		default:
			dst = utf8.AppendRune(dst, r)
		}
	}
	return append(dst, '"')
}
