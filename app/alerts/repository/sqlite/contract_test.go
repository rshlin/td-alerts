package sqlite_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"td-alerts/app/alerts/repository/repotest"
	alertslite "td-alerts/app/alerts/repository/sqlite"
	"td-alerts/app/platform/sqlite"
)

func TestContract(t *testing.T) {
	repotest.Run(t, open, repotest.Adapter{
		NewStore: func(db *sql.DB) repotest.Store { return alertslite.NewStore(db) },
		Insert:   alertslite.Insert,
		Rebind:   func(query string) string { return query },
		// The single writer connection serialises transactions: a second one waits
		// in database/sql, where no session reports it, so give it time to get there.
		Blocked: func(*sql.DB) bool {
			time.Sleep(100 * time.Millisecond)
			return true
		},
	})
}

// open opens a fresh database file; reopen closes it and opens the same file.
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
