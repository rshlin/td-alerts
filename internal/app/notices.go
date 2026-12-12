package app

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"time"
)

const (
	maxNoticeText    = 32 // bytes of an event, a status or a symbol
	maxFailedSymbols = 10
)

// notices logs the messages of one connection that carry no tick. Problems have a limit
// of their own, so that heartbeats cannot push a rejected subscription out of the log.
type notices struct {
	parsed, normal, problems limit
}

// limit allows the first few of something and then one per interval.
type limit struct {
	used int
	next int64
}

func (l *limit) allow(now int64, first int, interval time.Duration) bool {
	if l.used >= first && now < l.next {
		return false
	}
	l.used++
	l.next = now + int64(interval)
	return true
}

// log reads a message that a decoder has accepted. Nothing but the parts named here may
// be logged: the rest could repeat the API key.
func (c *notices) log(msg []byte, now int64) {
	if !c.parsed.allow(now, 100, 10*time.Millisecond) {
		return
	}
	var m struct {
		Event, Status  string
		Success, Fails []json.RawMessage
	}
	_ = json.Unmarshal(msg, &m) // a part of another type stays empty

	if m.Status == "ok" && len(m.Fails) == 0 {
		if c.normal.allow(now, 5, time.Minute) {
			slog.Info("feed message", "event", clip(m.Event), "status", m.Status, "success", len(m.Success), "fails", 0)
		}
		return
	}
	if !c.problems.allow(now, 10, time.Second) {
		return
	}
	failed := make([]string, min(len(m.Fails), maxFailedSymbols))
	for i := range failed {
		var entry struct{ Symbol string }
		_ = json.Unmarshal(m.Fails[i], &entry)
		failed[i] = clip(entry.Symbol)
	}
	slog.Warn("the feed reports a problem", "event", clip(m.Event), "status", clip(m.Status),
		"success", len(m.Success), "fails", len(m.Fails), "failed_symbols", fmt.Sprintf("%q", failed))
}

func clip(s string) string { return s[:min(len(s), maxNoticeText)] }
