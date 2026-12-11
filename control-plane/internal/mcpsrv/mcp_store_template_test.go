package mcpsrv

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// migratedTemplate is a SQLite database with every migration applied and the test tenants in it,
// made once per test binary. Applying the migrations is most of a store's setup (measured under
// -race: about 26 s of each newMCPServerAPITest on a shared host), and the package runs in
// ci.yml's go-race job against a 20-minute timeout; each test opens its own copy instead.
var migratedTemplate struct {
	once sync.Once
	dir  string
	path string
	err  error
}

func TestMain(m *testing.M) {
	code := m.Run()
	if migratedTemplate.dir != "" {
		_ = os.RemoveAll(migratedTemplate.dir)
	}
	os.Exit(code)
}

// openMigratedCopy opens a private copy of the migrated template in t's temp dir. Migrate still
// runs on it, finding every version applied, so anything it does besides the migrations happens
// as it would on a fresh store.
func openMigratedCopy(t *testing.T, ctx context.Context) *store.SQL {
	t.Helper()
	tpl := &migratedTemplate
	tpl.once.Do(func() {
		if tpl.dir, tpl.err = os.MkdirTemp("", "mcpsrv-store-"); tpl.err != nil {
			return
		}
		tpl.path = filepath.Join(tpl.dir, "cp.db")
		st, err := store.OpenSQLite(tpl.path)
		if err != nil {
			tpl.err = err
			return
		}
		defer st.Close()
		if tpl.err = st.Migrate(ctx); tpl.err != nil {
			return
		}
		for id, slug := range map[string]string{"tenant-a": "a", "tenant-b": "b", "t": "t"} {
			if _, tpl.err = st.DB().ExecContext(ctx,
				`INSERT INTO tenant(id, slug, name, status, limits, isolation, created_at) VALUES(?,?,?,'active','{}','shared',?)`,
				id, slug, slug, store.NowTS()); tpl.err != nil {
				return
			}
		}
		// Everything into the main file, so copying it alone copies the database.
		_, tpl.err = st.DB().ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	})
	if tpl.err != nil {
		t.Fatalf("migrated template: %v", tpl.err)
	}
	raw, err := os.ReadFile(tpl.path)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cp.db")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}
