package app

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Settings comes from the environment; each field names its variable and default.
//
// FEED_CONNECTIONS above 1 is only for a server that sends each symbol on one of them, as
// cmd/flood does. All connections send the same FEED_SUBSCRIBE, so from any other server
// every tick arrives once per connection, interleaved: volumes and averages are wrong,
// and prices seem to cross back and forth, which gives false alerts. DROP_DUPLICATES does
// not repair that.
type Settings struct {
	HTTPAddr   string // HTTP_ADDR=127.0.0.1:8080
	Shards     int    // SHARDS=4
	ShardBy    string // SHARD_BY=first_seen|hash: symbols get the shards in turn, or by their hash
	BatchTicks int    // BATCH_TICKS=256: ticks per batch sent to a shard
	FiringCap  int    // FIRING_CAP=256: firings per batch sent to the sequencer
	// INLINE_LIMIT=64: a read with at most this many ticks, and a batch with at most this many
	// firings, is processed by the goroutine that has it instead of waking another. 0 = never.
	InlineLimit        int
	ReadBuffer         int           // READ_BUFFER=524288: initial bytes per connection
	LogLevel           slog.Level    // LOG_LEVEL=info
	Feed               string        // FEED=none|ws|http
	FeedURL            Secret        // FEED_URL, ws:// or wss:// for FEED=ws, http:// or https:// for FEED=http
	Framing            string        // FRAMING=websocket for FEED=ws, ndjson|sse for FEED=http
	FeedHeader         Secret        // FEED_HEADER, one request header as "Name: value"
	FeedConnections    int           // FEED_CONNECTIONS=1: see above before using more
	FeedSubscribe      Secret        // FEED_SUBSCRIBE: text sent by FEED=ws after it has connected
	FeedHeartbeat      Secret        // FEED_HEARTBEAT: text sent by FEED=ws at intervals
	FeedHeartbeatEvery time.Duration // FEED_HEARTBEAT_EVERY=10s
	Decoder            string        // DECODER=scan|stdjson
	SymbolKey          string        // SYMBOL_KEY=symbol|symbol_exchange
	TSResolution       time.Duration // TS_RESOLUTION=1s: step of the feed's timestamps
	MaxSymbols         int           // MAX_SYMBOLS=1000000: symbols per shard that wildcard rules see
	// MAX_WILDCARD_SLOTS=20000000: pairs of a wildcard rule and a symbol in total, about
	// 200 bytes each, split evenly between the shards. Further pairs are not evaluated.
	MaxWildcardSlots int
	RulesDB          string // RULES_DB=var/rules.db

	// Limits for new rules: a series keeps up to n ticks or those of its window.
	MaxSeriesN int           // MAX_SERIES_N=100000
	MaxWindow  time.Duration // MAX_WINDOW=168h

	AckTimeout time.Duration // ACK_TIMEOUT=5s: how long HTTP waits for a rule change to take effect
	MaxPending int           // MAX_PENDING=1024: rule changes that have not taken effect yet

	HistoryTicks int // HISTORY_TICKS=4096: latest ticks retained per symbol for new rules
	// HISTORY_BUDGET=64000000: ticks of history memory in total, 24 bytes each, split
	// evenly between the shards.
	HistoryBudget int

	LogBytes int // LOG_BYTES=4294967296: memory for the firings that clients can still get
	// GRACE=30s: how long a disconnected owner is reported in /stats as a holder of the log
	Grace         time.Duration
	WriteDeadline time.Duration // WRITE_DEADLINE=5s: after it a client that does not read counts as disconnected

	// MAX_TIME_JUMP=24h, 0 = off: skip ticks whose time is further than this ahead of both
	// the symbol's latest time and the clock of this machine: rule 3 in docs/semantics.md
	MaxTimeJump time.Duration
	// The policies of rule 2 in docs/semantics.md. /stats counts such ticks either way.
	DropStale      bool // DROP_STALE=false: skip ticks older than the symbol's latest time
	DropDuplicates bool // DROP_DUPLICATES=false: skip ticks that repeat the symbol's previous one
}

// LoadSettings treats an empty variable as unset. The error names every invalid one.
func LoadSettings() (Settings, error) {
	var env environment
	s := Settings{
		HTTPAddr:           env.text("HTTP_ADDR", "127.0.0.1:8080"),
		Shards:             env.positive("SHARDS", 4),
		ShardBy:            env.oneOf("SHARD_BY", "first_seen", "hash"),
		BatchTicks:         env.positive("BATCH_TICKS", 256),
		FiringCap:          env.positive("FIRING_CAP", 256),
		InlineLimit:        env.notNegative("INLINE_LIMIT", 64),
		ReadBuffer:         env.positive("READ_BUFFER", 512<<10),
		Feed:               env.oneOf("FEED", "none", "ws", "http"),
		FeedURL:            NewSecret(env.text("FEED_URL", "")),
		FeedHeader:         NewSecret(env.text("FEED_HEADER", "")),
		FeedConnections:    env.positive("FEED_CONNECTIONS", 1),
		FeedSubscribe:      NewSecret(env.text("FEED_SUBSCRIBE", "")),
		FeedHeartbeat:      NewSecret(env.text("FEED_HEARTBEAT", "")),
		FeedHeartbeatEvery: env.duration("FEED_HEARTBEAT_EVERY", 10*time.Second),
		Decoder:            env.oneOf("DECODER", "scan", "stdjson"),
		SymbolKey:          env.oneOf("SYMBOL_KEY", "symbol", "symbol_exchange"),
		TSResolution:       env.duration("TS_RESOLUTION", time.Second),
		MaxSymbols:         env.positive("MAX_SYMBOLS", 1_000_000),
		MaxWildcardSlots:   env.positive("MAX_WILDCARD_SLOTS", 20_000_000),
		RulesDB:            env.text("RULES_DB", "var/rules.db"),

		MaxSeriesN: env.positive("MAX_SERIES_N", 100_000),
		MaxWindow:  env.duration("MAX_WINDOW", 7*24*time.Hour),

		AckTimeout: env.duration("ACK_TIMEOUT", 5*time.Second),
		MaxPending: env.positive("MAX_PENDING", 1024),

		HistoryTicks:  env.positive("HISTORY_TICKS", 4096),
		HistoryBudget: env.positive("HISTORY_BUDGET", 64_000_000),

		LogBytes:      env.positive("LOG_BYTES", 4<<30),
		Grace:         env.duration("GRACE", 30*time.Second),
		WriteDeadline: env.duration("WRITE_DEADLINE", 5*time.Second),

		MaxTimeJump:    env.durationOrZero("MAX_TIME_JUMP", 24*time.Hour),
		DropStale:      env.boolean("DROP_STALE"),
		DropDuplicates: env.boolean("DROP_DUPLICATES"),
	}
	if err := s.LogLevel.UnmarshalText([]byte(env.text("LOG_LEVEL", "info"))); err != nil {
		env.fail("LOG_LEVEL", "must be debug, info, warn or error")
	}
	switch s.Feed {
	case "ws":
		s.Framing = env.oneOf("FRAMING", "websocket")
		env.checkURL("FEED_URL", s.FeedURL.Reveal(), "ws", "wss")
	case "http":
		s.Framing = env.oneOf("FRAMING", "ndjson", "sse")
		env.checkURL("FEED_URL", s.FeedURL.Reveal(), "http", "https")
	}
	if _, _, ok := splitHeader(s.FeedHeader.Reveal()); !ok && s.FeedHeader != (Secret{}) {
		env.fail("FEED_HEADER", `must look like "Name: value", without spaces in the name and on one line`)
	}
	return s, errors.Join(env.errs...)
}

type environment struct{ errs []error }

func (e *environment) fail(name, problem string) {
	e.errs = append(e.errs, fmt.Errorf("%s: %s", name, problem))
}

func (e *environment) text(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func (e *environment) positive(name string, fallback int) int {
	n, err := strconv.Atoi(e.text(name, strconv.Itoa(fallback)))
	if err != nil || n <= 0 {
		e.fail(name, "must be a positive integer")
	}
	return n
}

func (e *environment) notNegative(name string, fallback int) int {
	n, err := strconv.Atoi(e.text(name, strconv.Itoa(fallback)))
	if err != nil || n < 0 {
		e.fail(name, "must be 0 or a positive integer")
	}
	return n
}

// boolean has the default false.
func (e *environment) boolean(name string) bool {
	b, err := strconv.ParseBool(e.text(name, "false"))
	if err != nil {
		e.fail(name, "must be true or false")
	}
	return b
}

func (e *environment) duration(name string, fallback time.Duration) time.Duration {
	d, err := time.ParseDuration(e.text(name, fallback.String()))
	if err != nil || d <= 0 {
		e.fail(name, "must be a positive duration such as 1s or 1ms")
	}
	return d
}

func (e *environment) durationOrZero(name string, fallback time.Duration) time.Duration {
	d, err := time.ParseDuration(e.text(name, fallback.String()))
	if err != nil || d < 0 {
		e.fail(name, "must be 0 or a positive duration such as 24h")
	}
	return d
}

// checkURL must not quote the URL.
func (e *environment) checkURL(name, text string, schemes ...string) {
	u, err := url.Parse(text)
	switch {
	case text == "":
		e.fail(name, "must be set when there is a FEED")
	case err != nil:
		e.fail(name, "is not a valid URL")
	case !slices.Contains(schemes, u.Scheme):
		e.fail(name, "must begin with "+strings.Join(schemes, ":// or ")+":// for this FEED")
	case u.Hostname() == "":
		e.fail(name, "has no host")
	case u.User != nil && schemes[0] == "ws":
		e.fail(name, "must not have a user and password, which FEED=ws does not send: use FEED_HEADER")
	}
	if err == nil && u.Port() != "" {
		if _, err := strconv.ParseUint(u.Port(), 10, 16); err != nil {
			e.fail(name, "has a port above 65535")
		}
	}
}

// splitHeader reports whether text is a header that net/http would send.
func splitHeader(text string) (name, value string, ok bool) {
	name, value, ok = strings.Cut(text, ":")
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	notInName := func(c rune) bool {
		letterOrDigit := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
		return !letterOrDigit && !strings.ContainsRune("!#$%&'*+-.^_`|~", c)
	}
	control := func(c rune) bool { return c < ' ' && c != '\t' || c == 0x7f }
	ok = ok && name != "" && !strings.ContainsFunc(name, notInName) && !strings.ContainsFunc(value, control)
	return name, value, ok
}

// oneOf takes the first value as the default.
func (e *environment) oneOf(name string, values ...string) string {
	v := e.text(name, values[0])
	if !slices.Contains(values, v) {
		e.fail(name, "must be one of "+strings.Join(values, ", "))
	}
	return v
}
