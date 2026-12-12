// Package postgres opens the Postgres database of the service and brings its
// schema up to date. Errors never carry the connection URL or its password.
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib" // registers "pgx"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// pingTimeout bounds the first connection, so a wrong host fails fast.
const pingTimeout = 5 * time.Second

// DB is the database. Postgres runs writers concurrently, so both fields hold the
// same pool; the two fields keep the shape of the SQLite platform.
type DB struct {
	Write *sql.DB
	Read  *sql.DB
}

// Open connects to the database at url with at most maxConns connections and
// applies the migrations that are not applied yet.
func Open(ctx context.Context, url string, maxConns int) (*DB, error) {
	// pgx quotes the URL in a parse error; only its cause is passed on.
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		if cause := errors.Unwrap(err); cause != nil {
			return nil, fmt.Errorf("postgres: invalid url: %w", cause)
		}
		return nil, errors.New("postgres: invalid url")
	}
	// The password is redacted from every later error, whatever the driver puts in it.
	password := cfg.Password
	fail := func(step string, err error) error {
		msg := err.Error()
		if password != "" && strings.Contains(msg, password) {
			return fmt.Errorf("postgres: %s: %s", step, strings.ReplaceAll(msg, password, "***"))
		}
		return fmt.Errorf("postgres: %s: %w", step, err)
	}

	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, fail("open", err)
	}
	db.SetMaxOpenConns(maxConns)
	pingCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fail("connect", err)
	}
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fail("migrate", err)
	}
	return &DB{Write: db, Read: db}, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	dir, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectPostgres, db, dir)
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
}

// Close closes the pool.
func (db *DB) Close() error {
	return db.Write.Close()
}
