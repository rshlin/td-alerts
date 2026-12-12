package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	maxNotice        = 1 << 20 // bytes of a message that is parsed for the log
	maxNoticeText    = 32      // bytes of an event, a status or a symbol
	maxFailedSymbols = 10

	minKeyPart   = 16 // bytes that a text may not have in common with a secret
	minKeyInside = 8  // bytes from which a value within the URL or the header may be a key
)

// notices logs the messages that carry no tick. Problems have a limit of their own, so
// that heartbeats cannot push a rejected subscription out of the log.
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

func (c *notices) allowProblem(now int64) bool { return c.problems.allow(now, 10, time.Second) }

// log reads a message that a decoder has accepted. Nothing but the parts named here may
// be logged, and those only through safeText: a server may repeat the API key.
func (c *notices) log(msg []byte, now int64, s *Settings) {
	if len(msg) > maxNotice {
		if c.allowProblem(now) {
			slog.Warn("a feed message without a tick is too long to read", "bytes", len(msg))
		}
		return
	}
	if !c.parsed.allow(now, 100, 10*time.Millisecond) {
		return
	}
	var m struct {
		Event   string            `json:"event"`
		Status  string            `json:"status"`
		Success []json.RawMessage `json:"success"`
		Fails   []json.RawMessage `json:"fails"`
	}
	err := json.Unmarshal(msg, &m)
	// The whole message, its status or its fails have another type, so they may well
	// tell of a problem.
	var other *json.UnmarshalTypeError
	unclear := errors.As(err, &other) && slices.Contains([]string{"", "status", "fails"}, other.Field)

	if (m.Status == "ok" || m.Status == "") && len(m.Fails) == 0 && !unclear {
		if c.normal.allow(now, 5, time.Minute) {
			slog.Info("feed message", "event", s.safeText(m.Event, maxNoticeText), "status", m.Status, "success", len(m.Success), "fails", 0)
		}
		return
	}
	if !c.allowProblem(now) {
		return
	}
	failed := make([]string, min(len(m.Fails), maxFailedSymbols))
	for i := range failed {
		var entry struct{ Symbol string }
		_ = json.Unmarshal(m.Fails[i], &entry)
		failed[i] = s.safeText(entry.Symbol, maxNoticeText)
	}
	slog.Warn("the feed reports a problem", "event", s.safeText(m.Event, maxNoticeText), "status", s.safeText(m.Status, maxNoticeText),
		"success", len(m.Success), "fails", len(m.Fails), "failed_symbols", fmt.Sprintf("%q", failed))
}

// safeText returns the first limit bytes of a text from the feed, or hidden if they show a key.
func (s *Settings) safeText(text string, limit int) string {
	// A key that begins within the shown part can be recognized by this much.
	text = text[:min(len(text), limit+minKeyPart-1)]
	for _, secret := range s.secrets() {
		if strings.Contains(text, secret) {
			return hidden
		}
		for i := 0; i+minKeyPart <= len(text); i++ {
			if strings.Contains(secret, text[i:i+minKeyPart]) {
				return hidden
			}
		}
	}
	return text[:min(len(text), limit)]
}

// secrets returns the secret settings and the values within the URL and the header that
// may be a key. The rest of FEED_SUBSCRIBE is not taken apart: its words, such as a
// symbol, are ordinary in an answer.
func (s *Settings) secrets() []string {
	var inside []string
	if u, err := url.Parse(s.FeedURL.Reveal()); err == nil {
		for pair := range strings.SplitSeq(u.RawQuery, "&") {
			_, value, _ := strings.Cut(pair, "=")
			plain, _ := url.QueryUnescape(value)
			inside = append(inside, value, plain)
		}
		password, _ := u.User.Password()
		inside = append(inside, password)
	}
	_, value, _ := splitHeader(s.FeedHeader.Reveal())
	inside = append(inside, value)
	inside = append(inside, strings.Fields(value)...) // the key of "Bearer key"
	inside = slices.DeleteFunc(inside, func(v string) bool { return len(v) < minKeyInside })

	whole := []string{s.FeedURL.Reveal(), s.FeedHeader.Reveal(), s.FeedSubscribe.Reveal(), s.FeedHeartbeat.Reveal()}
	whole = slices.DeleteFunc(whole, func(v string) bool { return v == "" })
	return append(whole, inside...)
}
