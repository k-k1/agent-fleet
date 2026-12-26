package store

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Cleanup()
	os.Exit(code)
}

// migratedPostgres is openMigratedSQLite's counterpart: the DSN of a Postgres database of the
// test's own that carries every migration, or ok=false when no test database is configured. A
// Migrate call on it is cheap.
//
// A test of the migrations themselves must use pgtest.Schema, or it checks a copy of their result.
func migratedPostgres(t testing.TB) (dsn string, ok bool) {
	t.Helper()
	return pgtest.Migrated(t, func(dsn string) error {
		st, err := OpenPostgres(dsn)
		if err != nil {
			return err
		}
		return errors.Join(st.Migrate(context.Background()), st.Close())
	})
}

// Without this, a template that lost its migrations would only make the suite slow again: most
// callers still run Migrate.
func TestMigratedPostgresCarriesEveryMigration(t *testing.T) {
	dsn, ok := migratedPostgres(t)
	if !ok {
		t.Skip("set AF_TEST_DATABASE_URL to run against Postgres")
	}
	st, err := OpenPostgres(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	files, err := st.mfs.ReadDir(st.mdir)
	if err != nil {
		t.Fatal(err)
	}
	var applied int
	if err := st.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM schema_migrations`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied == 0 || applied != len(files) {
		t.Fatalf("template records %d migrations, want %d", applied, len(files))
	}
}
