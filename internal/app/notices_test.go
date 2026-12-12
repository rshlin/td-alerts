package app

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"td-alerts/internal/adapters/firelog"
)

// A rejected subscription must show in the log, however many heartbeats came before it,
// and nothing but the known parts of a message may.
func TestRejectedSubscriptionIsLogged(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	defer slog.SetDefault(before)
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))

	fails := make([]string, 12)
	for i := range fails {
		fails[i] = fmt.Sprintf(`{"symbol":"BAD%d","note":"s3cret"}`, i)
	}
	fails[1] = `{"symbol":"LONG` + strings.Repeat("x", 1000) + `"}`
	fails[2] = `{"symbol":"two\nlines"}`
	const heartbeat = `{"event":"heartbeat","status":"ok"}` + "\n"
	feed := `{"event":"subscribe-status","status":"ok","success":[{"symbol":"A"},{"symbol":"B"}],"fails":null}` + "\n" +
		strings.Repeat(heartbeat, 50) +
		`{"event":"subscribe-status","status":"ok","success":[{"symbol":"A"}],"fails":[` + strings.Join(fails, ",") + "]}\n" +
		price("A", 1, 100) + "\n" +
		`{"event":"subscribe-status","status":"error","message":"s3cret","success":null,"fails":[]}` + "\n" +
		strings.Repeat(heartbeat, 100_000)

	e, shutdown := start(t, testSettings(), firelog.New(firelog.Config{}))
	ingest(t, e, strings.NewReader(feed))
	shutdown()

	if s := e.Stats(); s.OtherMessages != 100_053 || s.Ticks != 1 || s.Malformed != 0 {
		t.Errorf("%d other messages, %d ticks, %d malformed", s.OtherMessages, s.Ticks, s.Malformed)
	}
	var warnings, rest []string
	for line := range strings.Lines(log.String()) {
		if strings.Contains(line, "level=WARN") {
			warnings = append(warnings, line)
		} else {
			rest = append(rest, line)
		}
	}
	if len(warnings) != 2 {
		t.Fatalf("%d warnings, want 2: %q", len(warnings), warnings)
	}
	for _, part := range []string{"event=subscribe-status", "status=ok", "success=1", "fails=12", "BAD0", `two\\nlines`, "BAD9"} {
		if !strings.Contains(warnings[0], part) {
			t.Errorf("no %s in %s", part, warnings[0])
		}
	}
	if strings.Contains(warnings[0], "BAD10") || len(warnings[0]) > 600 {
		t.Errorf("too much of the failed symbols: %s", warnings[0])
	}
	if !strings.Contains(warnings[1], "status=error") {
		t.Error(warnings[1])
	}
	if len(rest) == 0 || !strings.Contains(rest[0], "success=2") || len(rest) > 10 {
		t.Errorf("%d lines on accepted messages: %q", len(rest), rest)
	}
	if strings.Contains(log.String(), "s3cret") {
		t.Error("the log holds other content of a message")
	}
}
