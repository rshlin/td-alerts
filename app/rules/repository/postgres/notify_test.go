package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	pgplatform "td-alerts/app/platform/postgres"
	"td-alerts/app/platform/postgres/pgtest"
	"td-alerts/app/rules/domain"
	rulespg "td-alerts/app/rules/repository/postgres"
	"td-alerts/app/rules/service"
)

// openDSN opens a fresh migrated schema and returns its DSN with a pool on it.
func openDSN(t *testing.T) (string, *pgplatform.DB) {
	t.Helper()
	dsn := pgtest.URL(t)
	return dsn, openPool(t, dsn)
}

// openPool opens a migrated pool on dsn, closed when the test ends.
func openPool(t *testing.T, dsn string) *pgplatform.DB {
	t.Helper()
	db, err := pgplatform.Open(t.Context(), dsn, 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// listen opens a connection that LISTENs on the rules channel.
func listen(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "LISTEN "+rulespg.Channel); err != nil {
		t.Fatal(err)
	}
	return conn
}

// next returns the next notification's payload, or "" when none comes in time.
func next(t *testing.T, conn *pgx.Conn, wait time.Duration) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	n, err := conn.WaitForNotification(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return ""
		}
		t.Fatal(err)
	}
	return n.Payload
}

func rule(id, user string, at time.Time) domain.Rule {
	return domain.Rule{
		ID: id, UserID: user, Name: id, Symbols: []string{"EVAL:A"},
		Condition: json.RawMessage(`{"left":{"price":{}},"op":"gt","right":{"value":1}}`),
		Class:     domain.ClassStream, CreatedAt: at,
	}
}

func TestInsertAndDeleteNotify(t *testing.T) {
	dsn, db := openDSN(t)
	conn := listen(t, dsn)
	store := rulespg.NewStore(db.Write, db.Read)
	ctx := t.Context()
	at := time.Unix(1_800_000_000, 0).UTC()

	if err := store.Insert(ctx, rule("r1", "u1", at)); err != nil {
		t.Fatal(err)
	}
	if got := next(t, conn, 5*time.Second); got != "r1" {
		t.Fatalf("insert notified %q, want r1", got)
	}
	// A failed insert (duplicate id) and a delete of nothing roll back their notification.
	if err := store.Insert(ctx, rule("r1", "u1", at)); err == nil {
		t.Fatal("duplicate insert succeeded")
	}
	if err := store.Delete(ctx, "u2", "r1"); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("delete of another user's rule: %v, want ErrNotFound", err)
	}
	if got := next(t, conn, 300*time.Millisecond); got != "" {
		t.Fatalf("a failed write notified %q", got)
	}
	if err := store.Delete(ctx, "u1", "r1"); err != nil {
		t.Fatal(err)
	}
	if got := next(t, conn, 5*time.Second); got != "r1" {
		t.Fatalf("delete notified %q, want r1", got)
	}
}

func TestLookupAndAllCrossUsers(t *testing.T) {
	_, db := openDSN(t)
	store := rulespg.NewStore(db.Write, db.Read)
	ctx := t.Context()
	at := time.Unix(1_800_000_000, 0).UTC()
	for i, r := range []domain.Rule{rule("b", "u2", at), rule("a", "u1", at.Add(time.Second))} {
		if err := store.Insert(ctx, r); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	got, ok, err := store.Lookup(ctx, "a")
	if err != nil || !ok || got.UserID != "u1" || !got.CreatedAt.Equal(at.Add(time.Second)) {
		t.Fatalf("Lookup(a) = %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := store.Lookup(ctx, "missing"); ok || err != nil {
		t.Fatalf("Lookup(missing) = %v, %v; want not found without error", ok, err)
	}
	all, err := store.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range all {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"b", "a"}) {
		t.Fatalf("All = %v, want b a (oldest first, every user)", ids)
	}
}
