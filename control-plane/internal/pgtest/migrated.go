package pgtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// template is the migrated database of this test binary, which Migrated clones.
var template struct {
	once    sync.Once
	name    string // "" until CREATE DATABASE succeeded
	options string // what CREATE DATABASE takes after TEMPLATE
	err     error
}

// Migrated creates a database that already carries every migration and returns its DSN, or
// ok=false when AF_TEST_DATABASE_URL is unset. It is dropped in a t.Cleanup, under the same
// rule as Schema: close every pool opened on the DSN before the test ends.
//
// migrate applies the migrations to the DSN it is given and closes what it opened. It runs once
// per test binary, on a template the later calls clone, so every caller in a binary passes the
// same function. Applying the migrations is most of a Postgres test's time (measured on a shared
// host: 1.4-3.3 s, against 0.1-0.25 s for a clone).
//
// A test of the migrations themselves takes a Schema, or it checks a copy of their result.
//
// The binary's TestMain calls Cleanup, which drops the template. The role in
// AF_TEST_DATABASE_URL needs CREATEDB.
func Migrated(t testing.TB, migrate func(dsn string) error) (dsn string, ok bool) {
	t.Helper()
	base := URL()
	if base == "" {
		return "", false
	}
	template.once.Do(func() { template.err = buildTemplate(base, migrate) })
	if template.err != nil {
		t.Fatalf("pgtest: migrated template: %v", template.err)
	}
	name, err := databaseName()
	if err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	if dsn, err = withDatabase(base, name); err != nil {
		t.Fatalf("pgtest: %v", err)
	}
	if err := adminExec(base, `CREATE DATABASE `+quote(name)+` TEMPLATE `+quote(template.name)+template.options); err != nil {
		t.Fatalf("pgtest: clone the migrated template: %v", err)
	}
	t.Cleanup(func() {
		// Without FORCE, so a pool the test left open fails it here.
		if err := adminExec(base, `DROP DATABASE `+quote(name)); err != nil {
			t.Errorf("pgtest: cleanup: drop database %s: %v", name, err)
		}
	})
	return dsn, true
}

// Cleanup drops the template Migrated built, if it built one. It is for TestMain, after m.Run:
// a t.Cleanup would drop the template with the first test that used it.
func Cleanup() {
	if template.name == "" {
		return
	}
	if err := adminExec(URL(), `DROP DATABASE `+quote(template.name)); err != nil {
		fmt.Fprintf(os.Stderr, "pgtest: drop template database %s: %v\n", template.name, err)
	}
	template.name = ""
}

func buildTemplate(base string, migrate func(dsn string) error) error {
	name, err := databaseName()
	if err != nil {
		return err
	}
	dsn, err := withDatabase(base, name)
	if err != nil {
		return err
	}
	var version int
	if err := withAdmin(base, func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&version)
	}); err != nil {
		return err
	}
	if version >= 150000 {
		// Half the time of the default WAL_LOG for a database of this size.
		template.options = ` STRATEGY FILE_COPY`
	}
	// template0, not the default template1, which may hold objects somebody put there.
	if err := adminExec(base, `CREATE DATABASE `+quote(name)+` TEMPLATE template0`); err != nil {
		return err
	}
	template.name = name
	return migrate(dsn)
}

func databaseName() (string, error) {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database suffix: %w", err)
	}
	return fmt.Sprintf("aftdb_%d_%s", os.Getpid(), hex.EncodeToString(suffix[:])), nil
}

func quote(name string) string { return pgx.Identifier{name}.Sanitize() }

func adminExec(base, stmt string) error {
	return withAdmin(base, func(ctx context.Context, db *sql.DB) error {
		_, err := db.ExecContext(ctx, stmt)
		return err
	})
}

func withAdmin(base string, f func(context.Context, *sql.DB) error) error {
	db, err := sql.Open("pgx", base)
	if err != nil {
		return fmt.Errorf("open %s: %w", EnvVar, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	return errors.Join(f(ctx, db), db.Close())
}

// withDatabase points a URL or keyword/value DSN at another database of the same server.
func withDatabase(dsn, name string) (string, error) {
	if strings.Contains(dsn, "search_path") {
		return "", fmt.Errorf("%s already sets search_path; drop it, the harness owns it", EnvVar)
	}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", fmt.Errorf("parse %s: %w", EnvVar, err)
		}
		// pgx lets these parameters override the path.
		q := u.Query()
		q.Del("dbname")
		q.Del("database")
		u.RawQuery = q.Encode()
		u.Path = "/" + name
		return u.String(), nil
	}
	// In the keyword/value form the last value of a key wins.
	return dsn + " dbname='" + name + "'", nil
}
