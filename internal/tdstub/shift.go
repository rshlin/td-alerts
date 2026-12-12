package tdstub

import (
	"hash/fnv"
	"strings"
	"time"
)

// The stub replays a recording as if it were live. Recorded time is the time inside the samples
// (UTC); stub time is the wall clock. They differ by the shift, a whole number of hours.
const (
	// MinLead is how far before the end of the recording "now" must fall at the moment the shift is chosen.
	MinLead = 12 * time.Hour
	// PublishDelayMin and PublishDelayMax bound how long after its close the API publishes a 1min bar.
	PublishDelayMin = 20 * time.Second
	PublishDelayMax = 56 * time.Second
	// ForexOffset is how far the real API moves forex datetimes when no timezone=UTC is requested.
	ForexOffset = 11 * time.Hour
)

// ComputeShift returns the smallest whole number of hours that places now at least MinLead before the
// end of the recording. It is never negative.
func ComputeShift(now, recordingEnd time.Time) time.Duration {
	over := now.Sub(recordingEnd.Add(-MinLead))
	if over <= 0 {
		return 0
	}
	hours := over / time.Hour
	if over%time.Hour != 0 {
		hours++
	}
	return hours * time.Hour
}

// RecordedTime maps the wall clock to the time axis of the recording.
func RecordedTime(now time.Time, shift time.Duration) time.Time {
	return now.Add(-shift).UTC()
}

// SymbolKey is the canonical form of a symbol: upper case, "/" replaced by "-" ("BTC/USD" -> "BTC-USD").
func SymbolKey(symbol string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(symbol), "/", "-"))
}

// PublishDelay is the deterministic delay, in [PublishDelayMin, PublishDelayMax], between the close of a
// 1min bar and the moment the API serves it. barStart is on the recorded time axis.
func PublishDelay(symbol string, barStart time.Time) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(SymbolKey(symbol)))
	var b [8]byte
	u := uint64(barStart.Unix())
	for i := range b {
		b[i] = byte(u >> (8 * i))
	}
	_, _ = h.Write(b[:])
	span := uint64((PublishDelayMax-PublishDelayMin)/time.Second) + 1
	return PublishDelayMin + time.Duration(h.Sum64()%span)*time.Second
}

// PublishedAt is the recorded time at which a bar of length barLen starting at barStart becomes visible:
// its close plus the publication delay of its last minute.
func PublishedAt(symbol string, barStart time.Time, barLen time.Duration) time.Time {
	last := barStart
	if barLen > time.Minute {
		last = barStart.Add(barLen - time.Minute)
	}
	return barStart.Add(barLen + PublishDelay(symbol, last))
}
