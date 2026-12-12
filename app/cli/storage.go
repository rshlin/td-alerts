package cli

import (
	"context"
	"database/sql"
	"errors"

	pgplatform "td-alerts/app/platform/postgres"
	"td-alerts/app/platform/sqlite"
	"td-alerts/app/server"
)

// storage is the one database of the process: Postgres when DATABASE_URL is set, else the SQLite
// file at DB_PATH. The wire_<module>.go functions pick the matching adapters by pg.
type storage struct {
	write, read *sql.DB
	pg          bool
	close       func() error
}

// openStorage opens the database the configuration names and brings its schema up to date.
func openStorage(ctx context.Context, cfg Config) (storage, error) {
	if url := cfg.DatabaseURL.Reveal(); url != "" {
		db, err := pgplatform.Open(ctx, url, cfg.DatabaseMaxConns)
		if err != nil {
			return storage{}, err
		}
		return storage{write: db.Write, read: db.Read, pg: true, close: db.Close}, nil
	}
	db, err := sqlite.Open(ctx, cfg.DBPath)
	if err != nil {
		return storage{}, err
	}
	return liteStorage(db), nil
}

// liteStorage is the storage over an open SQLite database.
func liteStorage(db *sqlite.DB) storage {
	return storage{write: db.Write, read: db.Read, close: db.Close}
}

// Close closes the database.
func (s storage) Close() error { return s.close() }

// check is the readiness check that pings the database.
func (s storage) check() server.Check {
	name := "sqlite"
	if s.pg {
		name = "postgres"
	}
	return server.Check{Name: name, Func: func(ctx context.Context) error {
		if s.write == s.read {
			return s.write.PingContext(ctx)
		}
		return errors.Join(s.write.PingContext(ctx), s.read.PingContext(ctx))
	}}
}
