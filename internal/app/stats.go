package app

import (
	"sync/atomic"

	"td-alerts/internal/domain"
)

// cacheLine is the line size of Apple's M cores; on other CPUs it is two lines.
const cacheLine = 128

// Stats is a snapshot. Its parts are read one after another, so they may be a few
// batches apart.
type Stats struct {
	Ticks            uint64 `json:"ticks"` // evaluated, without foreign ones
	ForeignTicks     uint64 `json:"foreign_ticks"`
	Malformed        uint64 `json:"malformed"` // messages skipped because they did not decode
	Firings          uint64 `json:"firings"`
	Symbols          int    `json:"symbols"`
	Slots            int    `json:"slots"`
	WildcardOverflow uint64 `json:"wildcard_overflow"`
	HistoryCapped    int    `json:"history_capped"`    // symbols that retain less because of HISTORY_BUDGET
	QueueDepth       []int  `json:"queue_depth"`       // batches and commands waiting, by shard
	IngestBlockedNS  int64  `json:"ingest_blocked_ns"` // total over all connections
	FeedConnected    int    `json:"feed_connected"`    // open connections
	FeedFailures     uint64 `json:"feed_failures"`     // connections that ended or did not open
	FeedReadBuffer   int    `json:"feed_read_buffer"`  // the kernel's, in bytes, of the latest connection
	// FeedSilentNS is, for each of the FEED_CONNECTIONS, how long ago bytes last came, in
	// its present or an earlier connection. Until the first bytes it counts from the start.
	FeedSilentNS  []int64   `json:"feed_silent_ns"`
	FeedDelayNS   Quantiles `json:"feed_delay_ns"`    // receive time - tick timestamp
	TickToFlushNS Quantiles `json:"tick_to_flush_ns"` // see RecordLatency
}

type Quantiles struct {
	P50  int64 `json:"p50"`
	P99  int64 `json:"p99"`
	P999 int64 `json:"p999"`
	Max  int64 `json:"max"`
}

// Quantiles summarises h, which must belong to the caller.
func (h *HDR) Quantiles() Quantiles {
	return Quantiles{P50: h.Quantile(0.5), P99: h.Quantile(0.99), P999: h.Quantile(0.999), Max: h.Quantile(1)}
}

// shardCounters is a copy of domain.ShardStats that other goroutines may read.
type shardCounters struct {
	ticks, foreign, firings, overflow atomic.Uint64
	symbols, slots, capped            atomic.Int64
}

func (c *shardCounters) publish(s domain.ShardStats) {
	c.ticks.Store(s.Ticks)
	c.foreign.Store(s.Foreign)
	c.firings.Store(s.Firings)
	c.overflow.Store(s.WildcardOverflow)
	c.symbols.Store(int64(s.Symbols))
	c.slots.Store(int64(s.Slots))
	c.capped.Store(int64(s.HistoryCapped))
}

// Stats may be called by any goroutine at any time.
func (e *Engine) Stats() Stats {
	s := Stats{
		Malformed:       e.malformed.Load(),
		IngestBlockedNS: e.blockedNS.Load(),
		FeedConnected:   int(e.feed.connected.Load()),
		FeedFailures:    e.feed.failures.Load(),
		FeedReadBuffer:  int(e.feed.readBuffer.Load()),
		FeedSilentNS:    e.feed.silentNS(),
	}
	var delay, latency HDR
	for _, sh := range e.shards {
		s.Ticks += sh.counters.ticks.Load()
		s.ForeignTicks += sh.counters.foreign.Load()
		s.Firings += sh.counters.firings.Load()
		s.WildcardOverflow += sh.counters.overflow.Load()
		s.Symbols += int(sh.counters.symbols.Load())
		s.Slots += int(sh.counters.slots.Load())
		s.HistoryCapped += int(sh.counters.capped.Load())
		s.QueueDepth = append(s.QueueDepth, len(sh.in))
		delay.Merge(&sh.feedDelay)
	}
	e.latency.mergeInto(&latency)
	s.FeedDelayNS, s.TickToFlushNS = delay.Quantiles(), latency.Quantiles()
	return s
}

// RecordLatency counts the times from the receipt of ticks at recv to the flush of their
// firings to a subscriber at now. Leave out insertion firings, whose FiringMeta.Recv is 0.
// It may be called by any goroutine.
func (e *Engine) RecordLatency(recv []int64, now int64) {
	for _, at := range recv {
		e.latency.record(now - at)
	}
}
