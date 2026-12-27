package main

import (
	"context"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func openMigratedSQLite(path string) (*store.SQL, error) { return storetest.OpenMigratedSQLite(path) }

// eachStoreDialect runs f on SQLite and, when AF_TEST_DATABASE_URL is set, Postgres.
func eachStoreDialect(t *testing.T, f func(t *testing.T, st *store.SQL)) {
	t.Run("sqlite", func(t *testing.T) { f(t, openLimitStore(t)) })
	t.Run("postgres", func(t *testing.T) {
		url, ok := storetest.MigratedPostgres(t)
		if !ok {
			t.Skip("set AF_TEST_DATABASE_URL to run the Postgres half")
		}
		st, err := store.OpenPostgres(url)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		if err := st.Migrate(context.Background()); err != nil {
			t.Fatal(err)
		}
		f(t, st)
	})
}
