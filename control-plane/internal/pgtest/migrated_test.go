package pgtest

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMain(m *testing.M) {
	code := m.Run()
	Cleanup()
	os.Exit(code)
}

func TestWithDatabase(t *testing.T) {
	for _, in := range []string{
		"postgres://u:p@/db?host=/run/pg&sslmode=disable",
		"postgres://u@localhost:5432/db?dbname=other",
		"postgres://u@localhost:5432/?database=other",
		"host=/run/pg dbname=db",
	} {
		got, err := withDatabase(in, "aftdb_1_ab")
		if err != nil {
			t.Errorf("withDatabase(%q): %v", in, err)
			continue
		}
		cfg, err := pgx.ParseConfig(got)
		if err != nil || cfg.Database != "aftdb_1_ab" {
			t.Errorf("withDatabase(%q) = %q: database %+v, %v", in, got, cfg, err)
		}
	}
	for _, in := range []string{"postgres://u@/db?search_path=x", "host=/run/pg search_path=x"} {
		if _, err := withDatabase(in, "d"); err == nil {
			t.Errorf("withDatabase(%q) accepted a URL that already sets search_path", in)
		}
	}
}

// Every clone starts from the migrated state, does not see another clone's rows, and is gone
// once its test ends; the migrations run once.
func TestMigratedClonesAndCleansUp(t *testing.T) {
	if URL() == "" {
		t.Skip("set AF_TEST_DATABASE_URL to exercise the Postgres test harness")
	}
	ctx := context.Background()
	runs := 0
	migrate := func(dsn string) error {
		runs++
		db, err := sql.Open("pgx", dsn)
		if err != nil {
			return err
		}
		defer db.Close()
		_, err = db.ExecContext(ctx, `CREATE TABLE tenant(id TEXT)`)
		return err
	}
	var names []string
	t.Run("pair", func(t *testing.T) {
		for range 2 {
			dsn, ok := Migrated(t, migrate)
			if !ok {
				t.Fatal("Migrated reported no database although URL is set")
			}
			db, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			var name string
			var rows int
			if err := db.QueryRowContext(ctx, `SELECT current_database(), (SELECT count(*) FROM tenant)`).Scan(&name, &rows); err != nil {
				t.Fatal(err)
			}
			if rows != 0 {
				t.Fatalf("clone %s starts with %d rows", name, rows)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO tenant VALUES('x')`); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
	})
	if runs != 1 {
		t.Errorf("the migrations ran %d times, want once", runs)
	}
	if len(names) != 2 || names[0] == names[1] {
		t.Fatalf("clones = %q, want two different databases", names)
	}
	admin, err := sql.Open("pgx", URL())
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	for _, n := range names {
		var left int
		if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM pg_database WHERE datname=$1`, n).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Errorf("database %s survived its test", n)
		}
	}
}
