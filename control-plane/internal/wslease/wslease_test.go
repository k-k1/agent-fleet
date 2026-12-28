package wslease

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

func TestLifecycleLeaseHeartbeatAndFencingCheckpoint(t *testing.T) {
	ctx := context.Background()
	st, err := storetest.OpenMigratedSQLite(filepath.Join(t.TempDir(), "cp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	tenant, _ := st.EnsureDefaultTenant(ctx)
	identity, _ := st.UpsertIdentity(ctx, "lease-heartbeat@example.com", "lease-heartbeat", "")
	member, _ := st.EnsureMembership(ctx, identity.ID, tenant.ID, "member")

	// A live holder renews beyond its original TTL, so another manager cannot
	// acquire the owner even after that first deadline has passed.
	live, err := AcquireWithTiming(ctx, st, member.ID, 300*time.Millisecond, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(650 * time.Millisecond)
	now := time.Now().UTC()
	acquired, err := st.AcquireSessionShareOwnerLease(ctx, member.ID, store.NewID(), TS(now), TS(now.Add(time.Second)))
	if err != nil {
		live.Close()
		t.Fatal(err)
	}
	if acquired {
		live.Close()
		t.Fatal("heartbeat did not preserve lifecycle lease ownership")
	}
	live.Close()

	// Simulate a paused CP whose heartbeat cannot run. Once a new holder acquires
	// the expired row, the old holder's CAS checkpoint must fail before the next
	// destructive lifecycle stage and its Close must not delete the new lease.
	old, err := AcquireWithTiming(ctx, st, member.ID, 100*time.Millisecond, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	newToken := store.NewID()
	now = time.Now().UTC()
	acquired, err = st.AcquireSessionShareOwnerLease(ctx, member.ID, newToken, TS(now), TS(now.Add(time.Second)))
	if err != nil || !acquired {
		old.Close()
		t.Fatalf("new holder acquired=%v err=%v", acquired, err)
	}
	started := false
	if err := old.Checkpoint(ctx); err == nil {
		started = true // represents the next wipe/start stage
	}
	if started {
		old.Close()
		t.Fatal("expired holder advanced past its fencing checkpoint")
	}
	fencedDir := filepath.Join(t.TempDir(), "must-survive")
	if err := os.MkdirAll(fencedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fencedFile := filepath.Join(fencedDir, "data")
	if err := os.WriteFile(fencedFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runtime.RemoveAllContext(old.Context(), fencedDir); err == nil {
		old.Close()
		t.Fatal("fenced holder entered cancellable wipe")
	}
	if _, err := os.Stat(fencedFile); err != nil {
		old.Close()
		t.Fatalf("fenced holder removed data: %v", err)
	}
	old.Close()
	now = time.Now().UTC()
	if renewed, err := st.RenewSessionShareOwnerLease(ctx, member.ID, newToken, TS(now), TS(now.Add(time.Second))); err != nil || !renewed {
		t.Fatalf("old holder removed/replaced new lease: renewed=%v err=%v", renewed, err)
	}
	if err := st.ReleaseSessionShareOwnerLease(ctx, member.ID, newToken); err != nil {
		t.Fatal(err)
	}
}
