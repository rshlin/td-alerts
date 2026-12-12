package timefmt

import (
	"testing"
	"time"
)

func TestFormat(t *testing.T) {
	plus4 := time.FixedZone("GST", 4*3600)
	tests := []struct {
		name   string
		format func(time.Time) string
		in     time.Time
		want   string
	}{
		{"milli pads", Milli, time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC), "2026-12-12T15:00:00.000Z"},
		{"milli truncates", Milli, time.Date(2026, 12, 12, 15, 0, 0, 480_999_999, time.UTC), "2026-12-12T15:00:00.480Z"},
		{"milli to UTC", Milli, time.Date(2026, 12, 12, 19, 0, 0, 120_000_000, plus4), "2026-12-12T15:00:00.120Z"},
		{"micro pads", Micro, time.Date(2026, 12, 12, 15, 4, 10, 12_000_000, time.UTC), "2026-12-12T15:04:10.012000Z"},
		{"micro truncates", Micro, time.Date(2026, 12, 12, 15, 4, 10, 12_345_678, time.UTC), "2026-12-12T15:04:10.012345Z"},
		{"micro to UTC", Micro, time.Date(2026, 12, 13, 1, 0, 0, 1000, plus4), "2026-12-12T21:00:00.000001Z"},
		{"date", Date, time.Date(2026, 11, 11, 23, 0, 0, 0, time.UTC), "2026-11-11"},
		{"date in UTC", Date, time.Date(2026, 11, 12, 1, 0, 0, 0, plus4), "2026-11-11"},
	}
	for _, tt := range tests {
		if got := tt.format(tt.in); got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestParse(t *testing.T) {
	tests := []struct {
		in   string
		want time.Time
	}{
		{"2026-12-12T15:00:00Z", time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)},
		{"2026-12-12T15:00:00.48Z", time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC)},
		{"2026-12-12T15:04:10.012345Z", time.Date(2026, 12, 12, 15, 4, 10, 12_345_000, time.UTC)},
		{"2026-12-12T19:00:00.120+04:00", time.Date(2026, 12, 12, 15, 0, 0, 120_000_000, time.UTC)},
		{"2026-12-12", time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)},
		{"1797087600", time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)},
		{"1797087600480", time.Date(2026, 12, 12, 15, 0, 0, 480_000_000, time.UTC)},
		{"0", time.Unix(0, 0).UTC()},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if err != nil {
			t.Errorf("Parse(%q): %v", tt.in, err)
			continue
		}
		if !got.Equal(tt.want) || got.Location() != time.UTC {
			t.Errorf("Parse(%q) = %v, want %v in UTC", tt.in, got, tt.want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, in := range []string{"", "yesterday", "2026-12-12 15:00:00", "-5", "1.5", "2026-13-01"} {
		if _, err := Parse(in); err == nil {
			t.Errorf("Parse(%q): want an error", in)
		}
	}
}

func TestRoundTrip(t *testing.T) {
	in := time.Date(2026, 12, 12, 15, 4, 10, 12_345_000, time.UTC)
	got, err := Parse(Micro(in))
	if err != nil || !got.Equal(in) {
		t.Errorf("Parse(Micro(t)) = %v, %v; want %v", got, err, in)
	}
}
