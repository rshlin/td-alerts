package postgres_test

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"

	"td-alerts/app/platform/postgres/pgtest"
	rulespg "td-alerts/app/rules/repository/postgres"
	"td-alerts/app/rules/repository/repotest"
	"td-alerts/app/rules/service"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestContract(t *testing.T) {
	repotest.Run(t, pgtest.Open, repotest.Adapter{
		NewStore:  func(write, read *sql.DB) service.Store { return rulespg.NewStore(write, read) },
		SaveState: rulespg.SaveState,
		Rebind:    rebind,
		Blocked:   blocked,
	})
}

// rebind numbers the ? placeholders: ? ? becomes $1 $2.
func rebind(query string) string {
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// blocked reports that another session of the database waits on a lock.
func blocked(db *sql.DB) bool {
	var waiting bool
	if err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND pid <> pg_backend_pid() AND datname = current_database())`).Scan(&waiting); err != nil {
		panic("pg_stat_activity: " + err.Error())
	}
	return waiting
}
