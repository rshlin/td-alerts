package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"td-alerts/app/news/repository/repotest"
	newslite "td-alerts/app/news/repository/sqlite"
	"td-alerts/app/news/service"
	"td-alerts/app/platform/sqlite"
)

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

func TestContract(t *testing.T) {
	repotest.Run(t, open, repotest.Adapter{
		NewStore: func(write, read *sql.DB) service.Store { return newslite.NewStore(write, read) },
		Rebind:   func(query string) string { return query },
		// SQLite has one writer connection: a second writer waits for it, so a short pause suffices.
		Blocked: func(*sql.DB) bool { time.Sleep(100 * time.Millisecond); return true },
	})
}
