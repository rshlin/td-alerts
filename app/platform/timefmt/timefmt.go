// Package timefmt is the one time format of the API: RFC 3339 in UTC with a
// fraction of exactly 3 or 6 digits, which every client (Python 3.8 included) parses.
package timefmt

import (
	"fmt"
	"strconv"
	"time"
)

const (
	milli = "2006-01-02T15:04:05.000Z07:00"
	micro = "2006-01-02T15:04:05.000000Z07:00"
	date  = time.DateOnly
)

// Milli formats t in UTC with milliseconds, for example 2026-12-12T15:00:00.480Z.
func Milli(t time.Time) string { return t.UTC().Format(milli) }

// Micro formats t in UTC with microseconds, for example 2026-12-12T15:04:10.012345Z.
// detected_at uses it, so that `since` set to a returned value finds that alert.
func Micro(t time.Time) string { return t.UTC().Format(micro) }

// Date formats the UTC date of t, for example 2026-11-11.
func Date(t time.Time) string { return t.UTC().Format(date) }

// unixMilliFrom is the smallest number read as milliseconds: as seconds it is the
// year 5138, as milliseconds 1973.
const unixMilliFrom = 100_000_000_000

// Parse reads an RFC 3339 time with any fraction, a date (midnight UTC) or a unix
// time in seconds or milliseconds. The result is in UTC.
func Parse(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(date, s); err == nil {
		return t, nil
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
		if n >= unixMilliFrom {
			return time.UnixMilli(n).UTC(), nil
		}
		return time.Unix(n, 0).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("time %q: want RFC 3339 (2026-12-12T15:00:00Z), a date (2026-12-12) or unix seconds or milliseconds", s)
}
