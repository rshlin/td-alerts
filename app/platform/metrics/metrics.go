// Package metrics is the only package that knows Prometheus. Each service declares
// a small interface with the methods it records; *Metrics implements all of them.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics records the service's metrics in its own registry.
type Metrics struct {
	registry       *prometheus.Registry
	credits        prometheus.Counter
	creditsLeft    prometheus.Gauge
	alertLatency   prometheus.Histogram
	ticks          prometheus.Counter
	ticksDropped   *prometheus.CounterVec
	reconnects     prometheus.Counter
	dataAge        prometheus.Gauge
	pendingSymbols prometheus.Gauge
	rulesSkipped   prometheus.Counter
}

// New returns metrics registered in a new registry, with the Go and process collectors.
func New() *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		credits: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "tdalerts_api_credits_total", Help: "Twelve Data API credits spent.",
		}),
		creditsLeft: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "tdalerts_api_credits_left", Help: "Twelve Data API credits left in the current minute window.",
		}),
		alertLatency: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "tdalerts_alert_latency_seconds",
			Help:    "Time from receiving a tick to committing the alerts it fired.",
			Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5},
		}),
		ticks: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "tdalerts_ticks_total", Help: "Ticks applied to the engine.",
		}),
		ticksDropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tdalerts_ticks_dropped_total", Help: "Ticks dropped, by reason.",
		}, []string{"reason"}),
		reconnects: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "tdalerts_feed_reconnects_total", Help: "Reconnections of the WebSocket feed.",
		}),
		dataAge: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "tdalerts_feed_data_age_seconds", Help: "Time from the start of the latest live tick's minute to its arrival.",
		}),
		pendingSymbols: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "tdalerts_feed_pending_symbols", Help: "Symbols needed but not subscribed.",
		}),
		rulesSkipped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "tdalerts_rules_skipped_total", Help: "Stored rules skipped at start because they no longer compile.",
		}),
	}
	m.registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.credits, m.creditsLeft, m.alertLatency, m.ticks, m.ticksDropped, m.reconnects, m.dataAge, m.pendingSymbols,
		m.rulesSkipped,
	)
	return m
}

// Handler serves the metrics in the Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// CreditsSpent adds n spent API credits.
func (m *Metrics) CreditsSpent(n int) { m.credits.Add(float64(n)) }

// CreditsLeft sets the API credits still available in the current window.
func (m *Metrics) CreditsLeft(n int) { m.creditsLeft.Set(float64(n)) }

// AlertLatency records the time from receiving a tick to committing its alerts.
func (m *Metrics) AlertLatency(d time.Duration) { m.alertLatency.Observe(d.Seconds()) }

// TickApplied counts a tick applied to the engine.
func (m *Metrics) TickApplied() { m.ticks.Inc() }

// TickDropped counts a dropped tick, for example reason "out_of_order".
func (m *Metrics) TickDropped(reason string) { m.ticksDropped.WithLabelValues(reason).Inc() }

// Reconnected counts a reconnection of the feed.
func (m *Metrics) Reconnected() { m.reconnects.Inc() }

// DataAge records the time from the start of the latest live tick's minute to its arrival.
func (m *Metrics) DataAge(d time.Duration) { m.dataAge.Set(d.Seconds()) }

// PendingSymbols sets the number of symbols waiting for a subscription slot.
func (m *Metrics) PendingSymbols(n int) { m.pendingSymbols.Set(float64(n)) }

// RuleSkipped counts a stored rule that could not be restored.
func (m *Metrics) RuleSkipped() { m.rulesSkipped.Inc() }
