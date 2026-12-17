package status

import "testing"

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

	// A record an older Agent wrote: the plan alone.
	_ = pendingPlans.Write(sid, "# Old")
	got, _ := ReadPendingPlan(sid)
	if id := PendingPlanID(sid); got != "# Old" || id == "" {
		t.Errorf("old record: plan %q, id %q", got, id)
	}
	RemovePendingPlan(sid)
	if id := PendingPlanID(sid); id != "" {
		t.Errorf("id %q after removal", id)
	}
}
