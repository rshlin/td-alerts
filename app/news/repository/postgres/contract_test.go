package postgres_test

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"

	newspg "td-alerts/app/news/repository/postgres"
	"td-alerts/app/news/repository/repotest"
	"td-alerts/app/news/service"
	"td-alerts/app/platform/postgres/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// rebind turns the ? placeholders of test-only SQL into $1, $2, …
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

// blocked reports that another session waits on a lock.
func blocked(db *sql.DB) bool {
	var waiting bool
	err := db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
		WHERE wait_event_type = 'Lock' AND pid <> pg_backend_pid())`).Scan(&waiting)
	return err == nil && waiting
}

func TestContract(t *testing.T) {
	repotest.Run(t, pgtest.Open, repotest.Adapter{
		NewStore: func(write, read *sql.DB) service.Store { return newspg.NewStore(write, read) },
		Rebind:   rebind,
		Blocked:  blocked,
	})
}
