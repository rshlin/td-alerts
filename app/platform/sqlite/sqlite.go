// Package sqlite opens the one SQLite file of the service and brings its schema up
// to date. SQLite runs as WebAssembly (ncruces/go-sqlite3), so no cgo is needed.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	_ "github.com/ncruces/go-sqlite3/driver" // registers "sqlite3"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

// readers is the size of the read-only pool.
const readers = 4

// DB is the database as two pools: one writer and many readers.
type DB struct {
	// Write is the only connection that writes. SQLite has one writer; further
	// write connections would only poll its lock.
	Write *sql.DB
	// Read is a read-only pool. With WAL, readers never wait for the writer.
	Read *sql.DB
}

// Open opens the database at path, creating it and its directory if needed, and
// applies the migrations that are not applied yet.
func Open(ctx context.Context, path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	// With WAL, synchronous=normal survives a killed process; a power failure can
	// lose the latest commits but never corrupts the file.
	write, err := open(path, "_pragma=journal_mode(wal)&_pragma=synchronous(normal)&_pragma=foreign_keys(1)", 1)
	if err != nil {
		return nil, err
	}
	if err := migrate(ctx, write); err != nil {
		_ = write.Close()
		return nil, fmt.Errorf("sqlite %s: migrate: %w", path, err)
	}
	// The writer has created the file and switched it to WAL, so readers can open it.
	read, err := open(path, "mode=ro", readers)
	if err != nil {
		_ = write.Close()
		return nil, err
	}
	return &DB{Write: write, Read: read}, nil
}

func open(path, params string, conns int) (*sql.DB, error) {
	// The busy timeout goes first, so that the other pragmas wait for a lock too.
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?_pragma=busy_timeout(5000)&" + params
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite %s: %w", path, err)
	}
	db.SetMaxOpenConns(conns)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlite %s: %w", path, err)
	}
	return db, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	dir, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db, dir)
	if err != nil {
		return err
	}
	_, err = p.Up(ctx)
	return err
}

// Close closes both pools.
func (db *DB) Close() error {
	return errors.Join(db.Read.Close(), db.Write.Close())
}
