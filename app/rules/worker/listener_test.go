package worker_test

import (
	"context"
	"database/sql"
	"net/url"
	"strings"
	"testing"
	"time"

	"td-alerts/app/platform/postgres/pgtest"
	"td-alerts/app/rules/worker"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// recorder collects what the listener calls.
type recorder struct {
	changed chan string
	resyncs chan struct{}
}

func newRecorder() *recorder {
	return &recorder{changed: make(chan string, 16), resyncs: make(chan struct{}, 16)}
}

func (r *recorder) handlers() worker.Handlers {
	return worker.Handlers{
		Changed: func(_ context.Context, id string) error { r.changed <- id; return nil },
		Resync:  func(context.Context) error { r.resyncs <- struct{}{}; return nil },
	}
}

func (r *recorder) wantResync(t *testing.T, why string) {
	t.Helper()
	select {
	case <-r.resyncs:
	case <-time.After(5 * time.Second):
		t.Fatalf("no resync: %s", why)
	}
}

func (r *recorder) wantChanged(t *testing.T, want string) {
	t.Helper()
	select {
	case got := <-r.changed:
		if got != want {
			t.Fatalf("changed %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no notification for %q", want)
	}
}

// start runs the listener on a fresh schema and returns a pool to notify through
// and the application_name the listener's connection carries.
func start(t *testing.T, opts worker.Options, h worker.Handlers) (*sql.DB, string) {
	t.Helper()
	dsn := pgtest.URL(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	app := "listener-" + strings.ReplaceAll(t.Name(), "/", "-")
	q := u.Query()
	q.Set("application_name", app)
	u.RawQuery = q.Encode()
	opts.URL = u.String()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- worker.New(opts, h).Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
	return db, app
}

func notify(t *testing.T, db *sql.DB, channel, payload string) {
	t.Helper()
	if _, err := db.Exec(`SELECT pg_notify($1, $2)`, channel, payload); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationsAndPeriodicResync(t *testing.T) {
	rec := newRecorder()
	const channel = "rules_test_periodic"
	db, _ := start(t, worker.Options{Channel: channel, Resync: 300 * time.Millisecond}, rec.handlers())
	rec.wantResync(t, "after connect")
	notify(t, db, channel, "r1")
	notify(t, db, channel, "r2")
	rec.wantChanged(t, "r1")
	rec.wantChanged(t, "r2")
	rec.wantResync(t, "periodic")
	rec.wantResync(t, "periodic, again")
}

func TestReconnectResyncs(t *testing.T) {
	rec := newRecorder()
	const channel = "rules_test_reconnect"
	db, app := start(t, worker.Options{Channel: channel, Resync: time.Hour, MinBackoff: 50 * time.Millisecond}, rec.handlers())
	rec.wantResync(t, "after connect")

	var killed int
	if err := db.QueryRow(`SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE application_name = $1`, app).Scan(&killed); err != nil {
		t.Fatal(err)
	}
	if killed != 1 {
		t.Fatalf("terminated %d listener connections, want 1", killed)
	}
	rec.wantResync(t, "after reconnect")
	notify(t, db, channel, "r3")
	rec.wantChanged(t, "r3")
}

func TestInvalidURLKeepsItOutOfTheError(t *testing.T) {
	err := worker.New(worker.Options{URL: "postgres://u:s3cret@host:notaport/db"}, worker.Handlers{}).Run(context.Background())
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("err = %v, want an error without the password", err)
	}
}
