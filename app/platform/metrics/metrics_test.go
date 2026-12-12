package metrics

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHandlerExposesRecordedValues(t *testing.T) {
	m := New()
	m.CreditsSpent(3)
	m.CreditsLeft(5)
	m.AlertLatency(20 * time.Millisecond)
	m.TickApplied()
	m.TickDropped("out_of_order")
	m.Reconnected()
	m.DataAge(2 * time.Second)
	m.PendingSymbols(7)
	m.RuleSkipped()

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body, _ := io.ReadAll(rec.Body)
	for _, line := range []string{
		"tdalerts_api_credits_total 3",
		"tdalerts_api_credits_left 5",
		"tdalerts_alert_latency_seconds_count 1",
		"tdalerts_ticks_total 1",
		`tdalerts_ticks_dropped_total{reason="out_of_order"} 1`,
		"tdalerts_feed_reconnects_total 1",
		"tdalerts_feed_data_age_seconds 2",
		"tdalerts_feed_pending_symbols 7",
		"tdalerts_rules_skipped_total 1",
		"go_goroutines",
	} {
		if !strings.Contains(string(body), line) {
			t.Errorf("metrics lack %q", line)
		}
	}
}
