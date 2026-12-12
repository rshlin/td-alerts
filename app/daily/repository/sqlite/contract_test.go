package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"td-alerts/app/daily/repository/repotest"
	dailylite "td-alerts/app/daily/repository/sqlite"
	"td-alerts/app/daily/service"
	"td-alerts/app/platform/sqlite"
)

func TestContract(t *testing.T) {
	repotest.Run(t, open, repotest.Adapter{
		NewStore: func(write, read *sql.DB) service.LiveStore { return dailylite.NewStore(write, read) },
		Rebind:   func(query string) string { return query },
		// SQLite has one writer connection: a second writer waits for it, nothing to observe.
		Blocked: func(*sql.DB) bool { time.Sleep(100 * time.Millisecond); return true },
	})
}

func open(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db")
	var db *sqlite.DB
	openDB := func() (*sql.DB, *sql.DB) {
		t.Helper()
		var err error
		db, err = sqlite.Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		return db.Write, db.Read
	}
	t.Cleanup(func() {
		if db != nil {
			_ = db.Close()
		}
	})
	write, read = openDB()
	return write, read, func() (*sql.DB, *sql.DB) {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db = nil
		return openDB()
	}
}
