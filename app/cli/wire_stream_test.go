package cli

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"td-alerts/app/platform/metrics"
	"td-alerts/app/platform/sqlite"
	"td-alerts/app/stream/domain"
	streamservice "td-alerts/app/stream/service"
)

// TestStoredRuleThatNoLongerCompilesIsSkipped starts over a database holding a
// rule the parser rejects: the start succeeds, the rule is logged at error
// level, counted, still listed, and the other rule is evaluated.
func TestStoredRuleThatNoLongerCompilesIsSkipped(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Write.Exec(`INSERT INTO rules VALUES
		('bad', 'u1', 'bad', '["EVAL:A"]', '{"left":{"vibes":{}},"op":"gt","right":{"value":1}}', 'stream', 1),
		('good', 'u1', 'good', '["EVAL:A"]', '{"left":{"price":{}},"op":"gt","right":{"value":1}}', 'stream', 2)`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	w := &wiring{store: liteStorage(db), metrics: metrics.New(), logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	w.cfg.Stream.Config = streamservice.DefaultConfig()
	for _, wire := range []func(*wiring) error{wireStream, wireRules} {
		if err := wire(w); err != nil {
			t.Fatalf("start failed: %v", err)
		}
	}

	if !strings.Contains(logs.String(), `"level":"ERROR","msg":"stored rule skipped: it no longer compiles","rule_id":"bad"`) {
		t.Errorf("no error log for the skipped rule:\n%s", logs.String())
	}
	rec := httptest.NewRecorder()
	w.metrics.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if body, _ := io.ReadAll(rec.Body); !strings.Contains(string(body), "tdalerts_rules_skipped_total 1") {
		t.Error("the skipped rule is not counted")
	}
	listed, err := w.rules.List(ctx, "u1")
	if err != nil || len(listed) != 2 {
		t.Fatalf("listed %d rules (%v), want both", len(listed), err)
	}

	ts := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)
	if _, err := w.stream.Ingest(ctx, []domain.Tick{{Symbol: "EVAL:A", Price: 0, TS: ts}, {Symbol: "EVAL:A", Price: 2, TS: ts.Add(time.Second)}}); err != nil {
		t.Fatal(err)
	}
	var fired []string
	rows, err := db.Read.Query(`SELECT rule_id FROM alerts`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		fired = append(fired, id)
	}
	if len(fired) != 1 || fired[0] != "good" {
		t.Fatalf("alerts of %v, want only the good rule", fired)
	}
}
