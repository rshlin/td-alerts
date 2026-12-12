package decoder

import "time"

// Numeric timestamps above these are in the next finer unit. Every limit is a time in 5138
// in the coarser unit, beyond int64 nanoseconds, and one in 1973 in the finer.
const (
	MaxSeconds = 1e11
	MaxMillis  = 1e14
	MaxMicros  = 1e17
)

// ParseTime reads a timestamp that is not a number: RFC 3339, also with a blank in the
// place of the T or without a zone, which then is UTC. It returns ns since 1970. It does
// not keep text and allocates only if text is not accepted.
func ParseTime(text string) (ns int64, ok bool) {
	const seconds = len(time.DateTime) // in text, the rest is a fraction and a zone
	if len(text) < seconds {
		return 0, false
	}
	offset := int64(0)
	if last := len(text) - 1; text[last] == 'Z' {
		text = text[:last]
	} else if at := len(text) - len("+00:00"); at >= seconds && (text[at] == '+' || text[at] == '-') {
		zone, err := time.Parse("15:04", text[at+1:])
		if err != nil {
			return 0, false
		}
		offset = int64(zone.Hour()*60+zone.Minute()) * int64(time.Minute)
		if text[at] == '-' {
			offset = -offset
		}
		text = text[:at]
	}
	layout := time.DateTime
	if text[len(time.DateOnly)] == 'T' {
		layout = "2006-01-02T15:04:05"
	}
	t, err := time.Parse(layout, text) // accepts a fraction too
	if err != nil || t.Year() < 1679 || t.Year() > 2261 {
		return 0, false // int64 ns hold only these years completely
	}
	return t.UnixNano() - offset, true
}
