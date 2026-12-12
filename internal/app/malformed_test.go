package app

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"td-alerts/internal/adapters/decoder"
	"td-alerts/internal/adapters/decoder/stdjson"
	"td-alerts/internal/adapters/firelog"
	"td-alerts/internal/adapters/framing"
	"td-alerts/internal/ports"
)

// The log must say what is wrong with a message without showing what it holds, whichever
// decoder is in use.
func TestMalformedMessageIsExplainedWithoutItsValues(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	long := strings.Repeat("k", 1000)
	many := make([]string, 1000)
	for i := range many {
		many[i] = fmt.Sprintf(`"key%d":{"key%d":1}`, i, i)
	}
	for _, tt := range []struct{ name, msg, want, not string }{
		{"value of the wrong type", `{"symbol":"A","ts":5,"timestamp":1,"price":"s3cret"}`, `[\"symbol\" \"ts\" \"timestamp\" \"price\"]`, ""},
		{"not JSON", `{"hidden":"s3cret","price":`, "not JSON", "hidden"},
		{"text", `s3cret`, "not JSON", ""},
		{"a value alone", `"s3cret"`, "not an object", ""},
		{"array", `[{"symbol":"A","last":1},{"s3cret":1}]`, `[\"symbol\" \"last\"]`, ""},
		{"empty array of arrays", `[[]]`, "not an object", ""},
		{"nested keys", `{"data":{"s3cret":[{"s3cret":1}]},"b":1}`, `[\"data\" \"b\"]`, ""},
		{"long key", `{"` + long + `":1}`, long[:32], long[:33]},
		{"many keys", "{" + strings.Join(many, ",") + "}", `\"key15\"] and more`, "key16"},
		{"line break in a key", `{"a\nb":"s3cret"}`, `a\\nb`, ""},
		{"the API key as a key", `{"` + key + `":1,"x":2}`, `[\"[secret]\" \"x\"]`, key[:16]},
		{"too long to read", `{"hidden":"` + strings.Repeat("x", 1<<20) + `"}`, "too long", "hidden"},
	} {
		for _, decoderName := range []string{"scan", "stdjson"} {
			t.Run(tt.name+"/"+decoderName, func(t *testing.T) {
				log := captureLog(t)
				settings := testSettings()
				settings.FeedURL = NewSecret("wss://feed.example/v1/price?apikey=" + key)
				e, shutdown := start(t, settings, firelog.New(firelog.Config{}))
				if decoderName == "stdjson" {
					e.newDecoder = func() ports.Decoder { return stdjson.New(decoder.Options{}) }
				}
				ingest(t, e, strings.NewReader(tt.msg+"\n"))
				shutdown()
				got := log.String()
				if strings.Count(got, "\n") != 1 || len(got) > 1000 {
					t.Fatalf("want one short line: %.2000s", got)
				}
				for _, part := range []string{"level=WARN", "err=", fmt.Sprintf("bytes=%d ", len(tt.msg)), tt.want, "suppressed=0 ", "total=1\n"} {
					if !strings.Contains(got, part) {
						t.Errorf("no %q in %s", part, got)
					}
				}
				if strings.Contains(got, "s3cret") || tt.not != "" && strings.Contains(got, tt.not) {
					t.Errorf("the log holds content of the message: %s", got)
				}
			})
		}
	}
}

// Connections share the limit, and every message that is not explained is in the number
// of some later line.
func TestMalformedMessagesAreExplainedOnceIn10Seconds(t *testing.T) {
	log := captureLog(t)
	synctest.Test(t, func(t *testing.T) {
		e, shutdown := start(t, testSettings(), firelog.New(firelog.Config{}))
		feed := strings.Repeat("{}\n", 1000)
		send := func() {
			if err := e.Ingest(t.Context(), stream{strings.NewReader(feed), io.Discard}, framing.NDJSON()); err != nil {
				t.Error(err)
			}
		}
		for range 5 {
			go send()
		}
		synctest.Wait()
		time.Sleep(10*time.Second - 1)
		send()
		time.Sleep(time.Nanosecond)
		send()
		shutdown()
	})
	var lines []string
	for line := range strings.Lines(log.String()) {
		lines = append(lines, line)
	}
	if len(lines) != 2 || !strings.Contains(lines[0], "suppressed=0 ") || !strings.Contains(lines[1], "suppressed=5999 total=6001\n") {
		t.Errorf("want 2 lines that account for 6001 messages: %q", lines)
	}
}
