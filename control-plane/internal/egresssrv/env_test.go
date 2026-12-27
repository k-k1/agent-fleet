package egresssrv

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
	"github.com/k-k1/agent-fleet/control-plane/internal/storetest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	storetest.Cleanup()
	os.Exit(code)
}

func openStore(t *testing.T) *store.SQL {
	t.Helper()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// testCP is a Control Plane with a store and one runtime family, asked the way package main's
// egressWorkspaces asks the manager.
type testCP struct {
	store     store.Store
	rtFactory runtime.RuntimeFactory
}

func (c *testCP) Runtime(ws store.Workspace) runtime.Runtime {
	return c.rtFactory.New(runtime.Workspace(ws), runtime.SecretKeys{}, nil)
}

func (c *testCP) AddressSnapshot(ctx context.Context) runtime.AddressSnapshot {
	if s, ok := c.rtFactory.(runtime.AddressSnapshotter); ok {
		return s.AddressSnapshot(ctx)
	}
	return nil
}

// workspaceFixture is a store with one running Workspace.
func workspaceFixture(t *testing.T) (*store.SQL, store.Workspace, *testCP) {
	t.Helper()
	ctx := context.Background()
	st := openStore(t)
	tenant, err := st.EnsureDefaultTenant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := st.UpsertIdentity(ctx, "member@example.com", "member", "")
	if err != nil {
		t.Fatal(err)
	}
	membership, err := st.EnsureMembership(ctx, identity.ID, tenant.ID, "member")
	if err != nil {
		t.Fatal(err)
	}
	ws := store.Workspace{ID: store.NewID(), TenantID: tenant.ID, MembershipID: membership.ID,
		ContainerName: "egress-fixture", Network: "n", DataDir: "d", AgentPort: "1", AgentToken: "t",
		State: "running", CreatedAt: store.NowTS()}
	if err := st.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	return st, ws, &testCP{store: st}
}

type stubFactory struct{ rt runtime.Runtime }

func (f stubFactory) New(runtime.Workspace, runtime.SecretKeys, []string) runtime.Runtime {
	return f.rt
}

// stoppedStub is the part of a runtime the address tests do not look at. Its state is empty.
type stoppedStub struct{}

func (stoppedStub) Start(context.Context) error  { return nil }
func (stoppedStub) Stop(context.Context) error   { return nil }
func (stoppedStub) State(context.Context) string { return "" }
func (stoppedStub) Endpoint() string             { return "" }
func (stoppedStub) Token() string                { return "" }
func (stoppedStub) Name() string                 { return "stopped-stub" }

func setLastActive(t *testing.T, st *store.SQL, wsID string, at time.Time) {
	t.Helper()
	if _, err := st.DB().Exec(`UPDATE workspace SET last_active_at=? WHERE id=?`, at.UTC().Format(time.RFC3339), wsID); err != nil {
		t.Fatal(err)
	}
}
