package tdstub

import (
	"testing"
	"time"
)

func TestComputeShift(t *testing.T) {
	end := time.Date(2026, 12, 12, 9, 48, 0, 0, time.UTC)
	for _, now := range []time.Time{
		end.Add(20*time.Hour + 17*time.Minute),
		end.Add(12 * time.Hour),
		end.Add(12*time.Hour + time.Second),
		end.Add(500 * time.Hour),
		end.Add(-time.Hour),
	} {
		got := ComputeShift(now, end)
		if got%time.Hour != 0 || got < 0 {
			t.Errorf("shift %s for now=%s is not a non-negative whole number of hours", got, now)
		}
		if lead := end.Sub(RecordedTime(now, got)); lead < MinLead {
			t.Errorf("now=%s: recorded now is only %s before the end, want at least %s", now, lead, MinLead)
		}
		if got > 0 && end.Sub(RecordedTime(now, got-time.Hour)) >= MinLead {
			t.Errorf("now=%s: shift %s is not the smallest one", now, got)
		}
	}
	if got := ComputeShift(end.Add(12*time.Hour), end); got != 24*time.Hour {
		t.Errorf("now exactly one MinLead after the end: shift %s, want 24h", got)
	}
}

func TestPublishDelayRangeAndDeterminism(t *testing.T) {
	start := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	seen := map[time.Duration]bool{}
	for i := range 2000 {
		m := start.Add(time.Duration(i) * time.Minute)
		d := PublishDelay("BTC/USD", m)
		if d < PublishDelayMin || d > PublishDelayMax {
			t.Fatalf("delay %s for %s is outside [%s, %s]", d, m, PublishDelayMin, PublishDelayMax)
		}
		if d != PublishDelay("btc-usd", m) {
			t.Fatalf("delay depends on the spelling of the symbol at %s", m)
		}
		seen[d] = true
	}
	if len(seen) < 30 {
		t.Errorf("delays take only %d distinct values over 2000 bars, want a spread", len(seen))
	}
	if got, want := PublishedAt("BTC/USD", start, 5*time.Minute), start.Add(5*time.Minute+PublishDelay("BTC/USD", start.Add(4*time.Minute))); !got.Equal(want) {
		t.Errorf("PublishedAt for a 5min bar = %s, want %s", got, want)
	}
}
