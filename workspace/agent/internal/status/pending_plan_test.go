package status

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

func TestPendingPlanRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "sid-plan"
	if id := PendingPlanID(sid); id != "" {
		t.Fatalf("id %q with no plan pending", id)
	}
	write := func(plan, call string) string {
		t.Helper()
		WritePendingPlanCall(sid, plan, call)
		if got, ok := ReadPendingPlan(sid); !ok || got != plan {
			t.Fatalf("plan read back as %q (%v), want %q", got, ok, plan)
		}
		id := PendingPlanID(sid)
		if id == "" {
			t.Fatal("a pending plan has no id")
		}
		return id
	}
	a := write("# Plan\nwith a \x00 inside", "toolu_1")
	if b := write("# Plan", "toolu_1"); b != a {
		t.Errorf("one call written twice: %q then %q", a, b)
	}
	if b := write("# Plan", "toolu_2"); b == a {
		t.Errorf("two calls share the id %q", a)
	}
	if b, c := write("# Plan", ""), write("# Plan", ""); b == c {
		t.Errorf("two writes without a call id share the id %q", b)
	}

	// A record an older Agent wrote: the plan alone, whatever it holds.
	for _, old := range []string{"# Old", "# Old\nnote\x00\n- next step", "# Old\nnote\x00call: the service\n- next step"} {
		_ = pendingPlans.Write(sid, old)
		got, _ := ReadPendingPlan(sid)
		if id := PendingPlanID(sid); got != old || id == "" {
			t.Errorf("old record %q: plan %q, id %q", old, got, id)
		}
	}
	RemovePendingPlan(sid)
	if id := PendingPlanID(sid); id != "" {
		t.Errorf("id %q after removal", id)
	}
}

// The same where the directory takes no changes at all, so the old record cannot be removed either.
func TestPendingPlanFailedWriteInAReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory mode")
	}
	t.Setenv("HOME", t.TempDir())
	const sid = "sid-plan"
	WritePendingPlanCall(sid, "# A", "toolu_1")
	for _, dir := range []string{filepath.Join(pendingPlans.Dir(), fstore.StagingSubdir), pendingPlans.Dir()} {
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	WritePendingPlanCall(sid, "# B", "toolu_2")
	if plan, ok := ReadPendingPlan(sid); ok || PendingPlanID(sid) != "" {
		t.Fatalf("plan %q (id %q) is still readable after another plan failed to be stored", plan, PendingPlanID(sid))
	}
}

// A record another hook stores right after the removal was tried stays, whether the removal worked
// or not.
func TestDropPendingPlanKeepsARecordStoredAfterTheRemoval(t *testing.T) {
	for name, fail := range map[string]bool{"removed": false, "not removed": true} {
		t.Setenv("HOME", t.TempDir())
		const sid = "sid-plan"
		WritePendingPlanCall(sid, "# A", "toolu_1")
		removeFile = func(path string) error {
			var err error
			if fail {
				err = os.ErrPermission
			} else if rmErr := os.Remove(path); rmErr != nil {
				t.Fatal(rmErr)
			}
			WritePendingPlanCall(sid, "# C", "toolu_3")
			return err
		}
		t.Cleanup(func() { removeFile = os.Remove })
		dropPendingPlanFile(pendingPlans.Path(sid))
		removeFile = os.Remove
		if plan, ok := ReadPendingPlan(sid); !ok || plan != "# C" || PendingPlanID(sid) != "call:toolu_3" {
			t.Errorf("%s: plan %q (%v), id %q, want the newer one", name, plan, ok, PendingPlanID(sid))
		}
	}
}

// A plan that cannot be stored must not leave the previous one readable in its place. A second
// write of the stored presentation may fail without losing it.
func TestPendingPlanFailedWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "sid-plan"
	WritePendingPlanCall(sid, "# A", "toolu_1")
	// A file in the staging directory's place fails every write, for root too.
	staging := filepath.Join(pendingPlans.Dir(), fstore.StagingSubdir)
	if err := os.Remove(staging); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staging, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	WritePendingPlanCall(sid, "# A", "toolu_1")
	if plan, ok := ReadPendingPlan(sid); !ok || plan != "# A" {
		t.Fatalf("the stored plan was lost: %q %v", plan, ok)
	}
	WritePendingPlanCall(sid, "# B", "toolu_2")
	if plan, ok := ReadPendingPlan(sid); ok || PendingPlanID(sid) != "" {
		t.Fatalf("plan %q (id %q) is still readable after another plan failed to be stored", plan, PendingPlanID(sid))
	}
}
