package sizing

import (
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const gib = 1024 * mib

func rungs(types ...string) []runtime.WorkspaceSlot {
	var out []runtime.WorkspaceSlot
	for i, t := range types {
		mem := int64(8192) << i
		out = append(out, runtime.WorkspaceSlot{InstanceType: t, MemMiB: mem, UsableMemMiB: mem - 512})
	}
	return out
}

func classes() runtime.WorkspaceSizing {
	return runtime.WorkspaceSizing{MemMeaning: runtime.MemMeaningSlot, SlotClasses: []runtime.WorkspaceSlotClass{
		{ID: "standard", Label: "Standard", Arch: "amd64", Slots: rungs("s.8", "s.16", "s.32")},
		{ID: "arm", Label: "Arm", Arch: "arm64", Slots: rungs("a.8", "a.16")},
	}}
}

func TestStoredLandsOnTheSmallestRungThatHolds(t *testing.T) {
	for _, tc := range []struct {
		mem  int64
		want int
	}{{0, 0}, {8 * gib, 0}, {8*gib + mib, 1}, {16 * gib, 1}, {64 * gib, 2}} {
		if ns := Stored(classes(), tc.mem, "standard"); ns.BaseIdx != tc.want || ns.Source != "stored" || ns.MemBytes != tc.mem {
			t.Errorf("%d MiB: %+v, want rung %d", tc.mem/mib, ns, tc.want)
		}
	}
	if ns := Stored(classes(), 0, "gone"); len(ns.BaseLadder) != 0 {
		t.Errorf("an undeclared class has rungs: %+v", ns)
	}
	limit := classes()
	limit.MemMeaning = runtime.MemMeaningLimit
	if ns := Stored(limit, 0, "standard"); len(ns.BaseLadder) != 0 {
		t.Errorf("a runtime without rungs has some: %+v", ns)
	}
}

// What Plan grants must be what WithBoost applies: a boost that is sold and then refused is one the
// member paid hours for and never got.
func TestPlanAndWithBoostAgree(t *testing.T) {
	for _, tc := range []struct {
		name, class string
		mem         int64
		pol         Policy
		reason      string
	}{
		{"granted", "standard", 0, Policy{Enabled: true}, ""},
		{"granted at the bounds", "standard", 0, Policy{Enabled: true, TenantMaxMem: 16 * gib, DeploymentMaxMem: 16 * gib, MaxMemMiB: 16384}, ""},
		{"off", "standard", 0, Policy{}, "disabled"},
		{"class not allowed", "standard", 0, Policy{Enabled: true, AllowedClasses: []string{"arm"}}, "class"},
		{"class not declared", "gone", 0, Policy{Enabled: true}, "unsupported"},
		{"top rung", "arm", 16 * gib, Policy{Enabled: true}, "top_rung"},
		{"tenant maximum", "standard", 0, Policy{Enabled: true, TenantMaxMem: 16*gib - 1}, "limit"},
		{"deployment maximum", "standard", 0, Policy{Enabled: true, DeploymentMaxMem: 16*gib - 1}, "limit"},
		{"highest boost rung", "standard", 0, Policy{Enabled: true, MaxMemMiB: 8192}, "limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := classes()
			ns := Stored(p, tc.mem, tc.class)
			target, reason := Plan(p, tc.pol, ns)
			if reason != tc.reason || (target == nil) != (tc.reason != "") {
				t.Fatalf("target %+v reason %q, want reason %q", target, reason, tc.reason)
			}
			ov := store.SizeOverride{SlotClass: tc.class, MemMiB: 16384, ExpiresAt: "2026-01-01T00:00:00Z"}
			if target != nil {
				ov.MemMiB = target.MemMiB
			}
			got := ns.WithBoost(p, tc.pol, ov)
			if target != nil {
				if got.Source != store.SizeOverrideBoost || got.MemBytes != target.MemMiB*mib || got.Until != ov.ExpiresAt || got.Note != "" {
					t.Fatalf("a granted boost is not applied: %+v", got)
				}
				return
			}
			if got.Source != "stored" || got.MemBytes != tc.mem || got.Note == "" {
				t.Fatalf("a refused boost must leave the box and say why: %+v", got)
			}
		})
	}
}

func TestLive(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for end, want := range map[string]bool{
		"": true, "2026-01-01T12:00:01Z": true, "2026-01-01T12:00:00Z": false, "2026-01-01T11:00:00Z": false, "soon": false,
	} {
		if got := Live(store.SizeOverride{ExpiresAt: end}, now); got != want {
			t.Errorf("end %q: live=%v, want %v", end, got, want)
		}
	}
}

func TestRunningBox(t *testing.T) {
	mem := func(mibs uint64) *uint64 { b := mibs * mib; return &b }
	for _, tc := range []struct {
		name, prefer, instance string
		mem                    *uint64
		want                   string // the instance type of the rung, "" when it cannot be told
	}{
		{"by instance type", "standard", "a.16", mem(8192), "a.16"},
		{"by the memory cap, in the class asked for", "arm", "", mem(16384), "a.16"},
		{"by the usable memory", "standard", "", mem(16384 - 512), "s.16"},
		{"an unknown type falls back to memory", "standard", "x.1", mem(32768), "s.32"},
		{"nothing matches", "standard", "x.1", mem(1000), ""},
		{"nothing measured", "standard", "", nil, ""},
	} {
		got := ""
		if b := RunningBox(classes(), tc.prefer, tc.instance, tc.mem); b != nil {
			got = b.InstanceType
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
