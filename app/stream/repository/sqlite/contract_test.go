package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"td-alerts/app/platform/sqlite"
	"td-alerts/app/stream/repository/repotest"
	streamlite "td-alerts/app/stream/repository/sqlite"
	"td-alerts/app/stream/service"
)

var _ service.Store = (*streamlite.Store)(nil)

func TestContract(t *testing.T) {
	repotest.Run(t, open, repotest.Adapter{
		NewStore: func(db *sql.DB) repotest.Store { return streamlite.NewStore(db) },
		Rebind:   func(query string) string { return query },
	})
}

// open opens a migrated SQLite file; reopen closes it and opens the same file.
func open(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db")
	var db *sqlite.DB
	openFile := func() (*sql.DB, *sql.DB) {
		t.Helper()
		var err error
		if db, err = sqlite.Open(context.Background(), path); err != nil {
			t.Fatal(err)
		}
		return db.Write, db.Read
	}
	t.Cleanup(func() { _ = db.Close() })
	write, read = openFile()
	return write, read, func() (*sql.DB, *sql.DB) {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		return openFile()
	}
}
