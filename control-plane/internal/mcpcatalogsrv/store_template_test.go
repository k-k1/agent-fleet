package mcpcatalogsrv

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// migratedTemplate is a SQLite database with every migration applied and the tenant "acme" in
// it and its administrator, made once per test binary; each newFakeCP opens its own copy. Applying the migrations was
// most of each test's time (measured: the package's tests took 327 s, and a -race run of the
// issuer confirmation alone passed 10 minutes on a shared host).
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
		if tpl.dir, tpl.err = os.MkdirTemp("", "mcpcatalogsrv-store-"); tpl.err != nil {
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
		tn, err := st.CreateTenant(ctx, "acme", "Acme")
		if tpl.err = err; err != nil {
			return
		}
		// The fake's administrator (fakeCP.TenantAdminFor answers identity "admin1"), for the
		// writes that check the role again in their own transaction.
		if _, tpl.err = st.DB().ExecContext(ctx, `INSERT INTO identity(id, email, user_key, role, status, last_login_at)
			VALUES('admin1', 'admin1@example.com', 'admin1', 'user', 'active', ?)`, store.NowTS()); tpl.err != nil {
			return
		}
		if _, tpl.err = st.DB().ExecContext(ctx, `INSERT INTO membership(id, identity_id, tenant_id, role, status, created_at)
			VALUES('m-admin1', 'admin1', ?, 'tenant_admin', 'active', ?)`, tn.ID, store.NowTS()); tpl.err != nil {
			return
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
