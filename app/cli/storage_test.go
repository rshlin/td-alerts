package cli

import (
	"context"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"td-alerts/app/platform/postgres/pgtest"
)

func TestStorageChoosesPostgresWhenURLSet(t *testing.T) {
	t.Run("DATABASE_URL set: postgres", func(t *testing.T) {
		cfg, err := loadConfig(withKey(map[string]string{"DATABASE_URL": pgtest.URL(t), "DATABASE_MAX_CONNS": "4",
			"DB_PATH": filepath.Join(t.TempDir(), "db")}))
		if err != nil {
			t.Fatal(err)
		}
		s, err := openStorage(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if !s.pg || s.check().Name != "postgres" {
			t.Fatalf("pg = %v, check %q, want postgres", s.pg, s.check().Name)
		}
		if err := s.check().Func(t.Context()); err != nil {
			t.Errorf("readiness: %v", err)
		}
		// rules.seq exists only in the Postgres schema.
		var n int
		if err := s.read.QueryRowContext(t.Context(),
			`SELECT count(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'rules' AND column_name = 'seq'`).Scan(&n); err != nil || n != 1 {
			t.Errorf("rules.seq columns = %d, %v; want 1", n, err)
		}
		if _, err := os.Stat(cfg.DBPath); !os.IsNotExist(err) {
			t.Errorf("SQLite file %s exists (%v), want none", cfg.DBPath, err)
		}
	})
	t.Run("DATABASE_URL empty: sqlite", func(t *testing.T) {
		cfg, err := loadConfig(withKey(map[string]string{"DB_PATH": filepath.Join(t.TempDir(), "db")}))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.DatabaseMaxConns != 10 {
			t.Errorf("DatabaseMaxConns = %d, want 10", cfg.DatabaseMaxConns)
		}
		s, err := openStorage(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if s.pg || s.check().Name != "sqlite" {
			t.Fatalf("pg = %v, check %q, want sqlite", s.pg, s.check().Name)
		}
		if err := s.check().Func(t.Context()); err != nil {
			t.Errorf("readiness: %v", err)
		}
		if _, err := os.Stat(cfg.DBPath); err != nil {
			t.Errorf("SQLite file: %v", err)
		}
	})
}

func TestDatabaseConfig(t *testing.T) {
	cfg, err := loadConfig(withKey(map[string]string{"DATABASE_URL": "postgres://u:s3cret@h/db"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := slogText(cfg); strings.Contains(got, "s3cret") {
		t.Errorf("logged config shows the password: %s", got)
	}
	if _, err := loadConfig(withKey(map[string]string{"DATABASE_MAX_CONNS": "0"})); err == nil || !strings.Contains(err.Error(), "DATABASE_MAX_CONNS") {
		t.Errorf("DATABASE_MAX_CONNS=0: %v, want an error naming it", err)
	}
}

// slogText is v as the JSON logger of serve prints it.
func slogText(v any) string {
	var b strings.Builder
	slog.New(slog.NewJSONHandler(&b, nil)).Info("x", "config", v)
	return b.String()
}

func TestServeFailsOnBadDatabaseURL(t *testing.T) {
	const password = "s3cretpw"
	wrong, err := url.Parse(pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	wrong.User = url.UserPassword(wrong.User.Username(), password)
	for name, dsn := range map[string]string{
		"wrong password":   wrong.String(),
		"unreachable host": "postgres://tdalerts:" + password + "@127.0.0.1:9/tdalerts?sslmode=disable",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadConfig(withKey(map[string]string{"DATABASE_URL": dsn, "TWELVEDATA_WS_URL": noFeed,
				"DB_PATH": filepath.Join(t.TempDir(), "db"), "HTTP_ADDR": "127.0.0.1:0"}))
			if err != nil {
				t.Fatal(err)
			}
			err = serve(context.Background(), cfg, slog.New(slog.DiscardHandler))
			if err == nil {
				t.Fatal("serve() = nil error, want the connect failure")
			}
			if strings.Contains(err.Error(), password) {
				t.Errorf("error shows the password: %v", err)
			}
		})
	}
}
