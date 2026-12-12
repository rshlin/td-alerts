package postgres_test

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"

	dailypg "td-alerts/app/daily/repository/postgres"
	"td-alerts/app/daily/repository/repotest"
	"td-alerts/app/daily/service"
	"td-alerts/app/platform/postgres/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestContract(t *testing.T) {
	repotest.Run(t, pgtest.Open, repotest.Adapter{
		NewStore: func(write, read *sql.DB) service.LiveStore { return dailypg.NewStore(write, read) },
		Rebind:   rebind,
		Blocked:  blocked,
	})
}

// rebind turns ? placeholders into $1, $2, ….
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

// blocked reports that another session of this database waits on a lock.
func blocked(db *sql.DB) bool {
	var n int
	err := db.QueryRow(`SELECT count(*) FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND pid <> pg_backend_pid() AND datname = current_database()`).Scan(&n)
	return err == nil && n > 0
}
