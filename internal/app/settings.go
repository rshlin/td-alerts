package app

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Settings comes from the environment; each field names its variable and default.
type Settings struct {
	HTTPAddr     string        // HTTP_ADDR=127.0.0.1:8080
	Shards       int           // SHARDS=4
	BatchTicks   int           // BATCH_TICKS=256: ticks per batch sent to a shard
	FiringCap    int           // FIRING_CAP=256: firings per batch sent to the sequencer
	ReadBuffer   int           // READ_BUFFER=524288: initial bytes per connection
	LogLevel     slog.Level    // LOG_LEVEL=info
	Feed         string        // FEED=none|ws|http
	FeedURL      string        // FEED_URL, required unless FEED=none
	Framing      string        // FRAMING=ndjson|sse, for FEED=http
	Decoder      string        // DECODER=scan|stdjson
	SymbolKey    string        // SYMBOL_KEY=symbol|symbol_exchange
	TSResolution time.Duration // TS_RESOLUTION=1s: step of the feed's timestamps
	MaxSymbols   int           // MAX_SYMBOLS=1000000: symbols per shard that wildcard rules see
	RulesDB      string        // RULES_DB=var/rules.db

	HistoryTicks int // HISTORY_TICKS=4096: latest ticks retained per symbol for new rules
	// HISTORY_BUDGET=64000000: ticks of history memory in total, 24 bytes each, split
	// evenly between the shards.
	HistoryBudget int

	LogBytes int // LOG_BYTES=4294967296: memory for the firings that clients can still get
	// GRACE=30s: how long a disconnected owner is reported in /stats as a holder of the log
	Grace         time.Duration
	WriteDeadline time.Duration // WRITE_DEADLINE=5s: after it a client that does not read counts as disconnected

	// The policies of rule 2 in docs/semantics.md. /stats counts such ticks either way.
	DropStale      bool // DROP_STALE=false: skip ticks older than the symbol's latest time
	DropDuplicates bool // DROP_DUPLICATES=false: skip ticks that repeat the symbol's previous one
}

// LoadSettings treats an empty variable as unset. The error names every invalid one.
func LoadSettings() (Settings, error) {
	var env environment
	s := Settings{
		HTTPAddr:     env.text("HTTP_ADDR", "127.0.0.1:8080"),
		Shards:       env.positive("SHARDS", 4),
		BatchTicks:   env.positive("BATCH_TICKS", 256),
		FiringCap:    env.positive("FIRING_CAP", 256),
		ReadBuffer:   env.positive("READ_BUFFER", 512<<10),
		Feed:         env.oneOf("FEED", "none", "ws", "http"),
		FeedURL:      env.text("FEED_URL", ""),
		Framing:      env.oneOf("FRAMING", "ndjson", "sse"),
		Decoder:      env.oneOf("DECODER", "scan", "stdjson"),
		SymbolKey:    env.oneOf("SYMBOL_KEY", "symbol", "symbol_exchange"),
		TSResolution: env.duration("TS_RESOLUTION", time.Second),
		MaxSymbols:   env.positive("MAX_SYMBOLS", 1_000_000),
		RulesDB:      env.text("RULES_DB", "var/rules.db"),

		HistoryTicks:  env.positive("HISTORY_TICKS", 4096),
		HistoryBudget: env.positive("HISTORY_BUDGET", 64_000_000),

		LogBytes:      env.positive("LOG_BYTES", 4<<30),
		Grace:         env.duration("GRACE", 30*time.Second),
		WriteDeadline: env.duration("WRITE_DEADLINE", 5*time.Second),

		DropStale:      env.boolean("DROP_STALE"),
		DropDuplicates: env.boolean("DROP_DUPLICATES"),
	}
	if err := s.LogLevel.UnmarshalText([]byte(env.text("LOG_LEVEL", "info"))); err != nil {
		env.fail("LOG_LEVEL", "must be debug, info, warn or error")
	}
	if s.Feed != "none" && s.FeedURL == "" {
		env.fail("FEED_URL", "must be set when FEED is "+s.Feed)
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

// oneOf takes the first value as the default.
func (e *environment) oneOf(name string, values ...string) string {
	v := e.text(name, values[0])
	if !slices.Contains(values, v) {
		e.fail(name, "must be one of "+strings.Join(values, ", "))
	}
	return v
}
