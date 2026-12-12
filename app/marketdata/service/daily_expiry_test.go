package service_test

import (
	"testing"
	"time"
)

// Expires follows the cache: zero before a load, the short cache while the expected bar is missing, the
// next close once it has come and settled.
func TestExpiresFollowsTheDailyCache(t *testing.T) {
	api, c := startFake(t, nyMeta, "2026-11-25", "2026-11-24")
	start := time.Date(2026, 11, 26, 21, 30, 0, 0, time.UTC) // Thanksgiving: the 11-26 bar never comes
	d, fc := newDaily(t, c, start)
	if got := d.Expires("AAPL"); !got.IsZero() {
		t.Fatalf("before any load: %s, want zero", got)
	}
	lastDate(t, d, "AAPL")
	if got, want := d.Expires("AAPL"), start.Add(2*time.Minute); !got.Equal(want) {
		t.Errorf("bar missing: %s, want %s", got, want)
	}
	if got := d.Expires("MSFT"); !got.IsZero() {
		t.Errorf("another symbol: %s, want zero", got)
	}

	api.setDates("2026-11-27", "2026-11-25", "2026-11-24")
	fc.Advance(time.Date(2026, 11, 27, 21, 30, 0, 0, time.UTC).Sub(fc.clock().Now()))
	lastDate(t, d, "AAPL")
	if got, want := d.Expires("AAPL"), time.Date(2026, 11, 30, 21, 15, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("bar settled: %s, want Monday's close %s", got, want)
	}
}
