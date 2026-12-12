package main

import (
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"syscall"
	"time"

	"td-alerts/internal/app"
)

type report struct {
	Ticks           int           `json:"ticks"`
	StaleTicks      uint64        `json:"stale_ticks"`
	DuplicateTicks  uint64        `json:"duplicate_ticks"`
	TicksPerSecond  float64       `json:"ticks_per_second"`  // until the last one was evaluated
	AlertsPerSecond float64       `json:"alerts_per_second"` // until the last one was received
	IngestBlockedNS int64         `json:"ingest_blocked_ns"`
	TickToFlushNS   app.Quantiles `json:"tick_to_flush_ns"`
	TickToReceiptNS app.Quantiles `json:"tick_to_receipt_ns"`
	Expected        int           `json:"expected"`
	Received        int           `json:"received"`
	Duplicates      int           `json:"duplicates"`
	Missing         int           `json:"missing"`
	Unexpected      int           `json:"unexpected"`
	RuleChanges     int64         `json:"rule_changes"` // that took effect during the flood
	Reconnects      int           `json:"reconnects"`
	Resyncs         int           `json:"resyncs"`
	PeakRSS         int64         `json:"peak_rss"`      // of the engine, the clients and the prepared feed
	PreparedFeed    int64         `json:"prepared_feed"` // bytes
	Problems        []string      `json:"problems"`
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
	line := func(q app.Quantiles) string {
		us := func(ns int64) time.Duration { return time.Duration(ns).Round(time.Microsecond) }
		return fmt.Sprintf("p50 %v  p99 %v  p999 %v  max %v", us(q.P50), us(q.P99), us(q.P999), us(q.Max))
	}
	result := "CLEAN"
	if len(r.Problems) > 0 {
		result = "FAILED"
	}
	_, err := fmt.Fprintf(w, `ticks            %d, %.0f/s, ingest blocked %v
disorder         %d stale, %d duplicate ticks
alerts           %.0f/s
tick to flush    %s
tick to receipt  %s
expected         %d
received         %d: duplicates %d, missing %d, unexpected %d
rule changes     %d during the flood
clients          %d reconnects, %d resyncs
peak RSS         %d MiB, of which prepared feed %d MiB
%s
`,
		r.Ticks, r.TicksPerSecond, time.Duration(r.IngestBlockedNS).Round(time.Millisecond),
		r.StaleTicks, r.DuplicateTicks,
		r.AlertsPerSecond, line(r.TickToFlushNS), line(r.TickToReceiptNS),
		r.Expected, r.Received, r.Duplicates, r.Missing, r.Unexpected,
		r.RuleChanges, r.Reconnects, r.Resyncs, r.PeakRSS>>20, r.PreparedFeed>>20, result)
	for _, p := range r.Problems {
		if err == nil {
			_, err = fmt.Fprintln(w, "-", p)
		}
	}
	return err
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
