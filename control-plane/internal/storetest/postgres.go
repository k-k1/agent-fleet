package storetest

import (
	"context"
	"errors"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/pgtest"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// MigratedPostgres is OpenMigratedSQLite's counterpart: the DSN of a Postgres database of the
// test's own that already carries the current schema, or ok=false when no test database is
// configured. It returns the DSN and not a store because some tests open it more than once.
//
// A test that exercises Migrate itself must keep calling pgtest.Schema.
func MigratedPostgres(t testing.TB) (dsn string, ok bool) {
	t.Helper()
	return pgtest.Migrated(t, func(dsn string) error {
		st, err := store.OpenPostgres(dsn)
		if err != nil {
			return err
		}
		return errors.Join(st.Migrate(context.Background()), st.Close())
	})
}
