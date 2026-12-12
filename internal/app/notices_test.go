package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/framing"
)

// captureLog returns what is logged until the end of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	var log bytes.Buffer
	before := slog.Default()
	t.Cleanup(func() { slog.SetDefault(before) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	return &log
}

// A rejected subscription must show in the log, however many heartbeats came before it,
// and nothing but the known parts of a message may.
func TestRejectedSubscriptionIsLogged(t *testing.T) {
	log := captureLog(t)
	fails := make([]string, 12)
	for i := range fails {
		fails[i] = fmt.Sprintf(`{"symbol":"BAD%d","note":"s3cret"}`, i)
	}
	fails[1] = `{"symbol":"LONG` + strings.Repeat("x", 1000) + `"}`
	fails[2] = `{"symbol":"two\nlines"}`
	const heartbeat = `{"event":"heartbeat"}` + "\n"
	feed := `{"event":"subscribe-status","status":"ok","success":[{"symbol":"A"},{"symbol":"B"}],"fails":null}` + "\n" +
		strings.Repeat(heartbeat, 50) +
		`{"event":"subscribe-status","status":"ok","success":[{"symbol":"A"}],"fails":[` + strings.Join(fails, ",") + "]}\n" +
		price("A", 1, 100) + "\n" +
		`{"event":"subscribe-status","status":"error","message":"s3cret","success":null,"fails":[]}` + "\n" +
		`[{"event":"subscribe-status","status":"error","message":"s3cret"}]` + "\n" +
		`{"event":"subscribe-status","status":500}` + "\n" +
		`{"event":"subscribe-status","fails":[{"symbol":"NOSTATUS"}]}` + "\n" +
		strings.Repeat(heartbeat, 100_000)

	e, shutdown := start(t, testSettings(), firelog.New(firelog.Config{}))
	ingest(t, e, strings.NewReader(feed))
	shutdown()

	if s := e.Stats(); s.OtherMessages != 100_056 || s.Ticks != 1 || s.Malformed != 0 {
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
	if len(warnings) != 5 {
		t.Fatalf("%d warnings, want 5: %q", len(warnings), warnings)
	}
	for _, part := range []string{"event=subscribe-status", "status=ok", "success=1", "fails=12", "BAD0", `two\\nlines`, "BAD9"} {
		if !strings.Contains(warnings[0], part) {
			t.Errorf("no %s in %s", part, warnings[0])
		}
	}
	if strings.Contains(warnings[0], "BAD10") || len(warnings[0]) > 600 {
		t.Errorf("too much of the failed symbols: %s", warnings[0])
	}
	if !strings.Contains(warnings[1], "status=error") || !strings.Contains(warnings[4], "NOSTATUS") {
		t.Error(warnings[1], warnings[4])
	}
	if len(rest) == 0 || !strings.Contains(rest[0], "success=2") || len(rest) > 10 {
		t.Errorf("%d lines on accepted messages: %q", len(rest), rest)
	}
	if strings.Contains(log.String(), "s3cret") {
		t.Error("the log holds other content of a message")
	}
}

// A server may repeat the key that it refuses. The ordinary texts of a subscription must
// stay readable although FEED_SUBSCRIBE has them too.
func TestEchoedKeyIsNotLogged(t *testing.T) {
	const long, short = "0123456789abcdef0123456789abcdef", "pa55word"
	settings := testSettings()
	settings.FeedURL = NewSecret("wss://feed.example/v1/price?apikey=" + long + "&other=sp%C3%A4cial%2Fkey")
	settings.FeedHeader = NewSecret("Authorization: Bearer " + short)
	settings.FeedSubscribe = NewSecret(`{"action":"subscribe","params":{"symbols":"BAD,EUR/USD","token":"sub-` + long + `"}}`)
	log := captureLog(t)
	var feed strings.Builder
	for _, echo := range []string{
		long, "key " + long, long[:16], "no such key: " + long[3:20], strings.Repeat("x", 25) + long,
		short, "key=" + short + ".", "späcial/key", "sp%C3%A4cial%2Fkey", "sub-" + long[:12],
	} {
		_, _ = fmt.Fprintf(&feed, `{"event":%q,"status":%q,"fails":[{"symbol":"BAD"},{"symbol":%q},{"symbol":"EUR/USD"}]}`+"\n", echo, echo, echo)
	}
	const messages = 10
	e, shutdown := start(t, settings, firelog.New(firelog.Config{}))
	ingest(t, e, strings.NewReader(feed.String()))
	shutdown()

	if n := strings.Count(log.String(), `event=[secret] status=[secret]`); n != messages {
		t.Errorf("%d messages with a hidden event and status, want %d", n, messages)
	}
	if n := strings.Count(log.String(), `[\"BAD\" \"[secret]\" \"EUR/USD\"]`); n != messages {
		t.Errorf("%d messages with only the key hidden among the symbols, want %d", n, messages)
	}
	if t.Failed() {
		t.Log(log)
	}
}

func TestHugeMessageIsCountedButNotRead(t *testing.T) {
	log := captureLog(t)
	huge := `{"event":"subscribe-status","status":"error","message":"` + strings.Repeat("x", 1<<20) + `"}`
	e, shutdown := start(t, testSettings(), firelog.New(firelog.Config{}))
	ingest(t, e, strings.NewReader(huge+"\n"))
	shutdown()
	if n := e.Stats().OtherMessages; n != 1 {
		t.Errorf("%d other messages", n)
	}
	if got := log.String(); !strings.Contains(got, fmt.Sprintf("bytes=%d", len(huge))) || strings.Contains(got, "subscribe-status") {
		t.Errorf("want the size and no content: %.500s", got)
	}
}

// A connection that gives a tick is opened again at once, so limits that began anew with
// each connection would not limit anything.
func TestNoticeLimitsOutliveReconnects(t *testing.T) {
	const reconnects = 300
	log := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		opened := 0
		feed := strings.Repeat(`{"event":"subscribe-status","status":"error"}`+"\n"+`{"event":"heartbeat"}`+"\n", 5) + price("A", 1, 100) + "\n"
		transport := openFunc(func(context.Context) (io.ReadWriteCloser, error) {
			if opened++; opened == reconnects {
				cancel()
			}
			return &cutConn{choppy{[]byte(feed), rand.New(rand.NewPCG(1, 0))}, io.EOF, func() {}}, nil
		})
		e, shutdown := start(t, testSettings(), firelog.New(firelog.Config{}))
		began := time.Now()
		e.keepConnected(ctx, transport, framing.NDJSON(), new(feedActivity))
		seconds := int(time.Since(began) / time.Second)
		shutdown()

		if n := strings.Count(log.String(), "the feed reports a problem"); n < 10 || n > 11+seconds {
			t.Errorf("%d problems logged in %d seconds", n, seconds)
		}
		if n := strings.Count(log.String(), "feed message"); n < 5 || n > 6+seconds/60 {
			t.Errorf("%d ordinary messages logged in %d seconds", n, seconds)
		}
	})
}
