package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"
)

const (
	malformedEvery = 10 * time.Second
	maxErrorText   = 200 // bytes
	maxKeyNames    = 16
)

// malformedLog picks the malformed messages that are explained in the log: one per
// malformedEvery for all connections, so that a feed of nothing else costs little.
type malformedLog struct {
	next  atomic.Int64  // none is explained before this time, ns
	total atomic.Uint64 // Engine.malformed as of the latest line
}

// due reports whether the caller must explain its message. recv may be long ago if the
// shards are behind.
func (l *malformedLog) due(recv int64) bool {
	next := l.next.Load()
	return recv >= next && l.next.CompareAndSwap(next, time.Now().Add(malformedEvery).UnixNano())
}

// logMalformed explains msg, which is the total-th malformed message. Nothing of it may be
// logged but the names of its keys, and those only through safeText: the rest may hold the
// API key.
func (e *Engine) logMalformed(err error, msg []byte, total uint64) {
	slog.Warn("malformed message skipped", "err", e.settings.safeText(err.Error(), maxErrorText), "bytes", len(msg),
		"keys", e.settings.keyNames(msg), "suppressed", total-e.malformedLog.total.Swap(total)-1, "total", total)
}

// keyNames lists the top-level keys of msg or, if it is an array, those of its first
// element.
func (s *Settings) keyNames(msg []byte) string {
	if len(msg) > maxNotice {
		return "not read, the message is too long"
	}
	if !json.Valid(msg) {
		return "none, not JSON"
	}
	// The message is valid, so the errors below cannot occur.
	d := json.NewDecoder(bytes.NewReader(msg))
	first, _ := d.Token()
	of := ""
	if first == json.Delim('[') {
		first, _ = d.Token()
		of = "first of the array: "
	}
	if first != json.Delim('{') {
		return of + "none, not an object"
	}
	var names []string
	for d.More() {
		if len(names) == maxKeyNames {
			return fmt.Sprintf("%s%q and more", of, names)
		}
		key, _ := d.Token()
		name, _ := key.(string)
		names = append(names, s.safeText(name, maxNoticeText))
		var value json.RawMessage
		_ = d.Decode(&value)
	}
	return fmt.Sprintf("%s%q", of, names)
}
