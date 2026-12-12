package postgres_test

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"

	"td-alerts/app/platform/postgres/pgtest"
	streampg "td-alerts/app/stream/repository/postgres"
	"td-alerts/app/stream/repository/repotest"
	"td-alerts/app/stream/service"
)

var _ service.Store = (*streampg.Store)(nil)

func TestMain(m *testing.M) { pgtest.Main(m) }

func TestContract(t *testing.T) {
	repotest.Run(t, pgtest.Open, repotest.Adapter{
		NewStore: func(db *sql.DB) repotest.Store { return streampg.NewStore(db) },
		Rebind:   rebind,
	})
}

// rebind numbers the ? placeholders of a test query as $1, $2, ...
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
