package sqlite_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"td-alerts/app/platform/sqlite"
	"td-alerts/app/rules/repository/repotest"
	ruleslite "td-alerts/app/rules/repository/sqlite"
	"td-alerts/app/rules/service"
)

func TestContract(t *testing.T) {
	repotest.Run(t, open, repotest.Adapter{
		NewStore:  func(write, read *sql.DB) service.Store { return ruleslite.NewStore(write, read) },
		SaveState: ruleslite.SaveState,
		Rebind:    func(query string) string { return query },
		// SQLite has one write connection: a second writer waits for it, not for a
		// lock the database could report.
		Blocked: func(*sql.DB) bool { time.Sleep(100 * time.Millisecond); return true },
	})
}

// open opens a fresh database file; reopen closes it and opens the same file.
func open(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db")
	var db *sqlite.DB
	openFile := func() (*sql.DB, *sql.DB) {
		t.Helper()
		var err error
		db, err = sqlite.Open(t.Context(), path)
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
	write, read = openFile()
	return write, read, func() (*sql.DB, *sql.DB) {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		db = nil
		return openFile()
	}
}
