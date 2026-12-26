package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// migratedSQLiteTemplate returns the bytes of an empty SQLite database with every migration
// applied, built once per test binary. Migrating from scratch re-parses the growing schema for
// each migration and was 96% of these tests' CPU time (#7118); copying the file is ~1 ms.
var migratedSQLiteTemplate = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "store-template-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "cp.db")
	st, err := OpenSQLite(path)
	if err != nil {
		return nil, err
	}
	if err := st.Migrate(context.Background()); err != nil {
		st.Close()
		return nil, fmt.Errorf("migrate template: %w", err)
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	// Closing the last connection checkpoints the WAL. A leftover one would hold pages the
	// copied main file lacks.
	if _, err := os.Stat(path + "-wal"); !os.IsNotExist(err) {
		return nil, fmt.Errorf("template still has a -wal file after Close (stat: %v)", err)
	}
	return os.ReadFile(path)
})

// openMigratedSQLite creates a fully migrated database at path and opens it. A Migrate call on
// it finds every version applied and is cheap.
//
// A test of the migrations themselves must use OpenSQLite, or it checks a copy of their result.
// So must a second handle on an existing database: this refuses a path that exists rather than
// overwrite it.
func openMigratedSQLite(path string) (*SQL, error) {
	raw, err := migratedSQLiteTemplate()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return OpenSQLite(path)
}

// Without this, a template that lost its migrations would only make the suite slow again: every
// caller still runs Migrate.
func TestOpenMigratedSQLiteCarriesEveryMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cp.db")
	st, err := openMigratedSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	files, err := migrationFS.ReadDir("migrations")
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
	if other, err := openMigratedSQLite(path); err == nil {
		other.Close()
		t.Fatal("a second call overwrote an existing database")
	}
}
