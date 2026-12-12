// Package repotest is the contract every rules repository passes: the SQLite and the
// Postgres adapters run the same tests through Run. Test support only: import it
// from _test.go files.
package repotest

import (
	"context"
	"database/sql"
	"testing"

	"td-alerts/app/rules/domain"
	"td-alerts/app/rules/service"
)

// Opener opens a fresh migrated database for the test. reopen closes it and opens
// the same database again, as a restart does.
type Opener func(t *testing.T) (write, read *sql.DB, reopen func() (write, read *sql.DB))

// Adapter is one rules repository under test.
type Adapter struct {
	// NewStore is the adapter's NewStore.
	NewStore func(write, read *sql.DB) service.Store
	// SaveState is the adapter's SaveState.
	SaveState func(ctx context.Context, tx *sql.Tx, states ...domain.RuleState) error
	// Rebind turns the ? placeholders of test-only SQL into the database's own.
	Rebind func(query string) string
	// Blocked reports that another session waits on a lock.
	Blocked func(db *sql.DB) bool
}

// Run runs the contract on the adapter.
func Run(t *testing.T, open Opener, a Adapter) {
	t.Run("TestSaveStateRoundTrip", func(t *testing.T) { testSaveStateRoundTrip(t, open, a) })
	t.Run("TestSaveStateRacesDelete", func(t *testing.T) { testSaveStateRacesDelete(t, open, a) })
	t.Run("TestStoreRoundTripAndUserScope", func(t *testing.T) { testStoreRoundTripAndUserScope(t, open, a) })
}
