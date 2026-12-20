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

// The id of the last plan the hook wrote stays once the pending record is gone, and is read from
// disk: the hook runs in a process of its own, and what is tied to it is typed in another.
func TestLastPlanID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "sid-last-plan"
	if id := LastPlanID(sid); id != "" {
		t.Fatalf("id %q before any plan", id)
	}
	WritePendingPlanCall(sid, "# A", "toolu_1")
	first := LastPlanID(sid)
	if first != "call:toolu_1" || first != PendingPlanID(sid) {
		t.Errorf("last %q, pending %q", first, PendingPlanID(sid))
	}
	RemovePendingPlan(sid)
	if PendingPlanID(sid) != "" || LastPlanID(sid) != first {
		t.Errorf("after the record is gone: %q", LastPlanID(sid))
	}
	WritePendingPlanCall(sid, "# B", "toolu_2")
	if got := LastPlanID(sid); got != "call:toolu_2" {
		t.Errorf("another plan: %q", got)
	}
	Remove(sid)
	if got := LastPlanID(sid); got != "" {
		t.Errorf("after the session's state is removed: %q", got)
	}
}
