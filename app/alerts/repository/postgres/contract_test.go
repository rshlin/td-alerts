package postgres_test

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"

	alertspg "td-alerts/app/alerts/repository/postgres"
	"td-alerts/app/alerts/repository/repotest"
	"td-alerts/app/platform/postgres/pgtest"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestContract(t *testing.T) {
	repotest.Run(t, pgtest.Open, repotest.Adapter{
		NewStore: func(db *sql.DB) repotest.Store { return alertspg.NewStore(db) },
		Insert:   alertspg.Insert,
		Rebind:   rebind,
		Blocked:  blocked,
	})
}

// rebind numbers the ? placeholders as $1, $2, …; the tests' SQL has no ? in literals.
func rebind(query string) string {
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r != '?' {
			b.WriteRune(r)
			continue
		}
		n++
		b.WriteString("$" + strconv.Itoa(n))
	}
	return b.String()
}

// blocked reports that another session of this database waits on a lock.
func blocked(db *sql.DB) bool {
	var waiting bool
	err := db.QueryRow(`
		SELECT EXISTS (SELECT 1 FROM pg_stat_activity
		WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid())`).Scan(&waiting)
	return err == nil && waiting
}
