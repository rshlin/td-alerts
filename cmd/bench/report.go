package main

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"slices"
	"syscall"
	"time"

	"td-alerts/internal/app"
	"td-alerts/internal/flood"
	"td-alerts/internal/oracle"
)

type report struct {
	Ticks           int     `json:"ticks"`
	StaleTicks      uint64  `json:"stale_ticks"`
	DuplicateTicks  uint64  `json:"duplicate_ticks"`
	TicksPerSecond  float64 `json:"ticks_per_second"`  // until the last one was evaluated, 0 = never
	AlertsPerSecond float64 `json:"alerts_per_second"` // until the last one was received
	IngestBlockedNS int64   `json:"ingest_blocked_ns"`
	// From the moment the engine has read a tick. The time a tick had to wait to be read
	// is not in them. An alert that had to wait for a client to reconnect is only in the
	// second.
	TickToFlushNS   app.Quantiles `json:"tick_to_flush_ns"`
	TickToReceiptNS app.Quantiles `json:"tick_to_receipt_ns"`
	// From the moment a tick was due: all waiting is in it. Only with a rate.
	DueToReceiptNS *app.Quantiles `json:"due_to_receipt_ns,omitempty"`
	// Alerts whose tick the engine has read before it was due. That cannot be: the clocks of
	// the schedule and of the receipts disagree, and DueToReceiptNS is wrong.
	ReadBeforeDue  int          `json:"read_before_due"`
	MaxLagNS       *int64       `json:"max_lag_ns,omitempty"` // of the engine's reads, or of the writes of cmd/flood, behind the schedule
	CPUNS          int64        `json:"cpu_ns"`               // of the engine, the clients and a feed in this process, during the flood
	Collections    uint32       `json:"collections"`          // of garbage during the flood
	Expected       int          `json:"expected"`
	Received       int          `json:"received"`
	Duplicates     int          `json:"duplicates"`
	Missing        int          `json:"missing"`
	Unexpected     int          `json:"unexpected"`
	Misrouted      int          `json:"misrouted"`    // received on the stream of another owner
	RuleChanges    int64        `json:"rule_changes"` // that took effect during the flood
	Reconnects     int          `json:"reconnects"`
	Resyncs        int          `json:"resyncs"`
	LongestPauseNS int64        `json:"longest_pause_ns"` // of the engine during the flood, within 0.1 s
	LogBlockedNS   int64        `json:"log_blocked_ns"`   // how long the log has waited for clients
	PeakLogBytes   int64        `json:"peak_log_bytes"`
	LogEvicted     uint64       `json:"log_evicted"`
	Stuck          *stuckReport `json:"stuck,omitempty"`
	PeakRSS        int64        `json:"peak_rss"`      // of the engine, the clients and the prepared feed
	PreparedFeed   int64        `json:"prepared_feed"` // bytes
	Problems       []string     `json:"problems"`
}

// stuckReport is what happened to the client of -stuck-client.
type stuckReport struct {
	Received int `json:"received"`
	Dropped  int `json:"dropped"` // connections that the server has closed
	Resyncs  int `json:"resyncs"`
}

// report compares what the subscribers have received with what the oracle expects.
func (b *bench) report(generator *flood.Generator) (*report, error) {
	r := &report{
		Ticks: b.ticks, StaleTicks: b.stats.Stale, DuplicateTicks: b.stats.Duplicates,
		RuleChanges: b.api.changes.Load(), IngestBlockedNS: b.stats.IngestBlockedNS,
		TickToFlushNS: b.stats.TickToFlushNS, PeakRSS: b.peakRSS,
		LongestPauseNS: int64(b.longestPause), LogBlockedNS: b.stats.Journal.BlockedNs,
		CPUNS: int64(b.cpu), Collections: b.collections, PeakLogBytes: b.peakLogBytes, LogEvicted: b.stats.Journal.Evicted,
	}
	if r.PeakLogBytes > b.logLimit {
		r.problem("the log took %d bytes, its limit is %d", r.PeakLogBytes, b.logLimit)
	}
	if b.stall != "" {
		r.problem("%s", b.stall)
	}
	if evaluated := b.evaluated.Load(); evaluated > 0 {
		r.TicksPerSecond = float64(b.ticks) / time.Duration(evaluated-b.start.Load()).Seconds()
	}
	for _, f := range b.feeds {
		r.PreparedFeed += int64(len(f.prepared))
	}
	got := b.collect(r, generator)
	if b.stuck != nil {
		b.reportStuck(r)
	}

	if done := int(b.api.done.Load()); done < b.api.wanted {
		r.problem("%d rule changes were not acknowledged: the alerts cannot be checked", b.api.wanted-done)
	} else if err := r.check(b.rules, b.policies, generator, got); err != nil {
		if b.stall == "" {
			return nil, err
		}
		r.problem("%v", err)
	}
	if r.Resyncs > 0 {
		r.problem("%d resyncs", r.Resyncs)
	}
	if r.Reconnects < b.reconnects {
		r.problem("%d reconnects of %d: too few alerts arrived to cut the connections", r.Reconnects, b.reconnects)
	}
	if s := b.stats; s.Ticks != uint64(b.ticks) || s.WildcardOverflow+s.WildcardRefused+s.TimeOutliers > 0 {
		r.problem("%d ticks evaluated, %d malformed, %d foreign, wildcard_overflow %d, wildcard_refused %d, time_outliers %d",
			s.Ticks, s.Malformed, s.ForeignTicks, s.WildcardOverflow, s.WildcardRefused, s.TimeOutliers)
	}
	return r, nil
}

// collect returns the alerts that arrived on the stream of the owner of their rule.
// Because a misrouted alert is left out, the oracle finds it missing on the stream where
// it belongs, whatever the other streams got.
func (b *bench) collect(r *report, generator *flood.Generator) []oracle.Fire {
	byID := make(map[string]*benchRule, len(b.rules))
	for _, rule := range b.rules {
		byID[rule.ID] = rule
	}
	var places map[string][]uint32
	if b.rate > 0 {
		places = generator.Places()
	}
	start := b.start.Load()
	scheduled := start
	if b.remote != nil {
		scheduled = b.remote.start
	}
	var fromRead, fromDue app.HDR
	withDue := 0
	var lastAt int64
	var got []oracle.Fire
	for _, s := range b.subscribers {
		r.Received += len(s.fires)
		r.Reconnects += s.cuts
		r.Resyncs += s.resyncs
		if s.disorder > 0 {
			r.problem("%s: %d alerts out of order: %q", s.url, s.disorder, s.samples)
		}
		misrouted, sample := 0, ""
		got = slices.Grow(got, len(s.fires))
		for _, f := range s.fires {
			lastAt = max(lastAt, f.at)
			at := &s.slots[f.slot]
			rule := byID[at.rule]
			if rule != nil && rule.Owner != s.owner {
				misrouted++
				sample = fmt.Sprintf("rule %s of %s", at.rule, rule.Owner)
				continue
			}
			got = append(got, oracle.Fire{RuleID: at.rule, Symbol: at.symbol, FireNo: f.fireNo, N: f.n, Up: f.up})
			if rule != nil && rule.insertedAt(at.symbol, f.n) {
				continue
			}
			fromRead.Record(f.at - f.recv)
			if rule != nil && rule.Pair != nil {
				continue // n may be that of the other symbol
			}
			if place := places[at.symbol]; f.n-1 < uint64(len(place)) {
				due := scheduled + int64(generator.DueAfter(int(place[f.n-1])))
				fromDue.Record(f.at - due)
				withDue++
				if min(f.recv, f.at) < due {
					r.ReadBeforeDue++
				}
			}
		}
		if misrouted > 0 {
			r.Misrouted += misrouted
			r.problem("%s: %d alerts of other owners, such as one for %s", s.url, misrouted, sample)
		}
	}
	r.TickToReceiptNS = fromRead.Quantiles()
	if b.rate > 0 {
		due, lag := fromDue.Quantiles(), int64(0)
		if b.remote != nil {
			lag = b.remote.maxLag
		}
		for _, f := range b.feeds {
			lag = max(lag, f.maxLag.Load())
		}
		r.DueToReceiptNS, r.MaxLagNS = &due, &lag
		if r.ReadBeforeDue*1000 > withDue {
			r.problem("%d of %d alerts are for ticks read before they were due: due to receipt is wrong", r.ReadBeforeDue, withDue)
		}
	}
	if r.Received > 0 && start > 0 {
		r.AlertsPerSecond = float64(r.Received) / time.Duration(lastAt-start).Seconds()
	}
	return got
}

// reportStuck checks what the stuck client got. The oracle cannot: a part is missing.
func (b *bench) reportStuck(r *report) {
	s := b.stuck
	r.Stuck = &stuckReport{Received: len(s.fires), Dropped: s.dropped, Resyncs: s.resyncs}
	if b.longestPause > b.pauseLimit {
		r.problem("the engine paused for %v with a stuck client, want at most %v", b.longestPause, b.pauseLimit)
	}
	if s.dropped != 1 || s.resyncs != 1 {
		r.problem("the stuck client was disconnected %d times and got %d resyncs, want 1 and 1", s.dropped, s.resyncs)
	}
	if s.disorder > 0 {
		r.problem("the stuck client: %d alerts out of order: %q", s.disorder, s.samples)
	}
	owned := map[string]bool{}
	for _, rule := range b.rules {
		owned[rule.ID] = rule.Owner == s.owner
	}
	for _, at := range s.slots {
		if !owned[at.rule] {
			r.problem("the stuck client got alerts of rule %s, which is not of %s", at.rule, s.owner)
			return
		}
	}
}

// check asks the oracle.
func (r *report) check(planned []*benchRule, policies oracle.Policies, generator *flood.Generator, got []oracle.Fire) error {
	rules := make([]oracle.Rule, 0, len(planned))
	for _, rule := range planned {
		if !rule.unseen {
			rules = append(rules, rule.Rule)
		}
	}
	checked, err := oracle.Check(rules, policies.Kept(generator.Replay()), got)
	if err != nil {
		return fmt.Errorf("oracle: %w", err)
	}
	r.Expected = checked.Expected
	r.Duplicates, r.Missing, r.Unexpected = checked.Duplicates, checked.Missing, checked.Unexpected
	if !checked.Clean() {
		r.problem("duplicates %q, missing %q, unexpected %q",
			checked.FirstDuplicates, checked.FirstMissing, checked.FirstUnexpected)
	}
	if r.Expected == 0 {
		r.problem("no alerts expected: the run proves nothing")
	}
	return nil
}

// insertedAt reports whether a firing on tick n is an insertion firing. These carry the
// receipt time of a tick that came long before the rule.
func (r *benchRule) insertedAt(symbol string, n uint64) bool {
	if r.Symbol == "*" {
		return r.FromBySymbol[symbol] == n
	}
	return r.From == n
}

func (r *report) problem(format string, args ...any) {
	r.Problems = append(r.Problems, fmt.Sprintf(format, args...))
}

func (r *report) print(w io.Writer, asJSON bool) error {
	if asJSON {
		out := json.NewEncoder(w)
		out.SetIndent("", "  ")
		return out.Encode(r)
	}
	us := func(ns int64) time.Duration { return time.Duration(ns).Round(time.Microsecond) }
	line := func(q app.Quantiles) string {
		return fmt.Sprintf("p50 %v  p99 %v  p999 %v  max %v", us(q.P50), us(q.P99), us(q.P999), us(q.Max))
	}
	due := "(only with -rate)"
	if r.DueToReceiptNS != nil {
		due = fmt.Sprintf("%s; feed at most %v behind schedule, %d read before due",
			line(*r.DueToReceiptNS), us(*r.MaxLagNS), r.ReadBeforeDue)
	}
	stuck := "none"
	if s := r.Stuck; s != nil {
		stuck = fmt.Sprintf("%d alerts received, disconnected %d times, %d resyncs", s.Received, s.Dropped, s.Resyncs)
	}
	result := "CLEAN"
	if len(r.Problems) > 0 {
		result = "FAILED"
	}
	_, err := fmt.Fprintf(w, `ticks            %d, %.0f/s, ingest blocked %v
disorder         %d stale, %d duplicate ticks
alerts           %.0f/s
latency
  read to flush    %s  (to connected clients)
  read to receipt  %s
  due to receipt   %s
expected         %d
received         %d: duplicates %d, missing %d, unexpected %d, of another owner %d
rule changes     %d during the flood
clients          %d reconnects, %d resyncs
stuck client     %s
engine           longest pause %v
log              at most %.1f MiB, %d alerts evicted, waited %v for clients
peak RSS         %d MiB, of which prepared feed %d MiB
collections      %d
CPU time         %v
%s
`,
		r.Ticks, r.TicksPerSecond, time.Duration(r.IngestBlockedNS).Round(time.Millisecond),
		r.StaleTicks, r.DuplicateTicks,
		r.AlertsPerSecond, line(r.TickToFlushNS), line(r.TickToReceiptNS), due,
		r.Expected, r.Received, r.Duplicates, r.Missing, r.Unexpected, r.Misrouted,
		r.RuleChanges, r.Reconnects, r.Resyncs, stuck, time.Duration(r.LongestPauseNS).Round(time.Millisecond),
		float64(r.PeakLogBytes)/(1<<20), r.LogEvicted, time.Duration(r.LogBlockedNS).Round(time.Millisecond), r.PeakRSS>>20, r.PreparedFeed>>20, r.Collections, time.Duration(r.CPUNS).Round(time.Millisecond), result)
	for _, p := range r.Problems {
		if err == nil {
			_, err = fmt.Fprintln(w, "-", p)
		}
	}
	return err
}

func cpuTime() time.Duration {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
}

func peakRSS() (int64, error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, err
	}
	if runtime.GOOS == "darwin" {
		return usage.Maxrss, nil
	}
	return usage.Maxrss * 1024, nil
}
