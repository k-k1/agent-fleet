// Package sizing is the rules that turn a stored size into a box: the rung a memory requirement
// lands on, the one rung a member's Boost adds (ADR 0139 decision 5), and why a boost does not apply.
// Everything here is a function over values. The manager reads the store, the clock and the Agent, and
// drops its caches (control-plane/workspace_boost.go).
package sizing

import (
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const mib = 1024 * 1024

// Policy is what the tenant and the deployment allow a boost. A memory bound of 0 is no bound.
type Policy struct {
	Enabled bool
	// AllowedClasses are the machine classes of the tenant; empty is no restriction.
	AllowedClasses []string
	// TenantMaxMem and DeploymentMaxMem are in bytes, MaxMemMiB is the memory of the highest rung a
	// boost may reach.
	TenantMaxMem, DeploymentMaxMem int64
	MaxMemMiB                      int64
}

// Box is one box on the sizing wire.
type Box struct {
	Class        string `json:"class,omitempty"`
	ClassLabel   string `json:"class_label,omitempty"`
	InstanceType string `json:"instance_type,omitempty"`
	Arch         string `json:"arch,omitempty"`
	VCPU         int    `json:"vcpu,omitempty"`
	MemMiB       int64  `json:"mem_mib"`
	UsableMemMiB int64  `json:"usable_mem_mib,omitempty"`
}

// BoxOf is the box of one rung of a class.
func BoxOf(p runtime.WorkspaceSizing, class string, s runtime.WorkspaceSlot) *Box {
	b := &Box{Class: class, InstanceType: s.InstanceType, VCPU: s.VCPU, MemMiB: s.MemMiB, UsableMemMiB: s.UsableMemMiB}
	for _, c := range p.SlotClasses {
		if c.ID == class {
			b.ClassLabel, b.Arch = c.Label, c.Arch
		}
	}
	return b
}

// NextStart is the answer to "what will the next start run on, and why".
type NextStart struct {
	MemBytes  int64
	SlotClass string
	// Source is where MemBytes/SlotClass came from: "stored" (the member's stored choice or
	// the tenant default), "boost" or, later, "auto".
	Source string
	// Until is when the deciding override ends (RFC3339 UTC), "" for a stored choice.
	Until string
	// Note is why an override that exists was NOT applied, "" otherwise.
	Note string

	// The base box: what the next start would run on with no override. A boost is one rung
	// above it. Zero value when the runtime has no rungs.
	BaseClass  string
	BaseLadder []runtime.WorkspaceSlot
	BaseIdx    int
}

// Stored is the next start with no override: the box that baseMem bytes in baseClass land on. Its
// BaseLadder is empty on a runtime without rungs, where nothing can override it.
func Stored(p runtime.WorkspaceSizing, baseMem int64, baseClass string) NextStart {
	ns := NextStart{MemBytes: baseMem, SlotClass: baseClass, Source: "stored", BaseClass: baseClass}
	if p.MemMeaning != runtime.MemMeaningSlot {
		return ns
	}
	if ns.BaseLadder = ladderOf(p, baseClass); len(ns.BaseLadder) > 0 {
		ns.BaseIdx = RungIndex(ns.BaseLadder, baseMem)
	}
	return ns
}

// Live reports whether an override has not ended at now. An unreadable end counts as ended: the
// override is then inert, never an error.
func Live(ov store.SizeOverride, now time.Time) bool {
	if ov.ExpiresAt == "" {
		return true
	}
	exp, err := time.Parse(time.RFC3339, ov.ExpiresAt)
	return err == nil && now.Before(exp)
}

// WithBoost is ns with a live boost on top, or ns with a Note that says why the boost is not applied.
func (ns NextStart) WithBoost(p runtime.WorkspaceSizing, pol Policy, ov store.SizeOverride) NextStart {
	switch {
	case !pol.Enabled:
		ns.Note = "boost is switched off for this tenant"
		return ns
	case ov.SlotClass != ns.BaseClass:
		ns.Note = "the boost was for another machine class"
		return ns
	case !classUsable(p, pol, ov.SlotClass):
		ns.Note = "the boost's machine class is not available here"
		return ns
	}
	idx := slices.IndexFunc(ns.BaseLadder, func(s runtime.WorkspaceSlot) bool { return s.MemMiB == ov.MemMiB })
	switch {
	case idx < 0:
		ns.Note = "the boost's rung is no longer declared"
		return ns
	case idx <= ns.BaseIdx:
		ns.Note = "the boost is no bigger than the box the next start already uses"
		return ns
	case !pol.allows(ns.BaseLadder[idx]):
		ns.Note = "the boost's rung is above a memory limit"
		return ns
	}
	ns.MemBytes = ns.BaseLadder[idx].MemMiB * mib
	ns.Source = store.SizeOverrideBoost
	ns.Until = ov.ExpiresAt
	return ns
}

// Plan is what pressing Boost would take: the rung one above the next-start box's base. With no
// target, reason says why: "unsupported" | "disabled" | "class" | "top_rung" | "limit".
func Plan(p runtime.WorkspaceSizing, pol Policy, ns NextStart) (target *runtime.WorkspaceSlot, reason string) {
	switch {
	case len(ns.BaseLadder) == 0:
		return nil, "unsupported"
	case !pol.Enabled:
		return nil, "disabled"
	case !classUsable(p, pol, ns.BaseClass):
		// The base class is a last-resort fallback the overlay would refuse: a boost granted
		// here would never apply, so say so up front.
		return nil, "class"
	case ns.BaseIdx+1 >= len(ns.BaseLadder):
		return nil, "top_rung"
	}
	t := ns.BaseLadder[ns.BaseIdx+1]
	if !pol.allows(t) {
		return nil, "limit"
	}
	return &t, ""
}

// RunningBox finds the declared rung a running workspace is on, from what the Agent measured
// (instance type first, the cgroup memory cap in bytes as the fallback; "" and nil when it could not
// measure them). nil when it cannot be told: the caller then offers no restart rather than guessing.
func RunningBox(p runtime.WorkspaceSizing, preferClass, instanceType string, memMax *uint64) *Box {
	type cand struct {
		class string
		slot  runtime.WorkspaceSlot
	}
	var all []cand
	if len(p.SlotClasses) == 0 {
		for _, s := range p.Slots {
			all = append(all, cand{"", s})
		}
	}
	for _, c := range p.SlotClasses {
		for _, s := range c.Slots {
			all = append(all, cand{c.ID, s})
		}
	}
	pick := func(match func(runtime.WorkspaceSlot) bool) *Box {
		var found *cand
		for i := range all {
			if match(all[i].slot) && (found == nil || all[i].class == preferClass && found.class != preferClass) {
				found = &all[i]
			}
		}
		if found == nil {
			return nil
		}
		return BoxOf(p, found.class, found.slot)
	}
	if instanceType != "" {
		if b := pick(func(s runtime.WorkspaceSlot) bool { return s.InstanceType == instanceType }); b != nil {
			return b
		}
	}
	if memMax != nil && *memMax > 0 {
		cap := int64(*memMax) / mib
		return pick(func(s runtime.WorkspaceSlot) bool {
			return s.MemMiB == cap || (s.UsableMemMiB > 0 && s.UsableMemMiB == cap)
		})
	}
	return nil
}

// ladderOf returns the ascending rungs of a class; the profile's default ladder when the
// deployment declared no classes.
func ladderOf(p runtime.WorkspaceSizing, classID string) []runtime.WorkspaceSlot {
	if len(p.SlotClasses) == 0 {
		return p.Slots
	}
	for _, c := range p.SlotClasses {
		if c.ID == classID {
			return c.Slots
		}
	}
	return nil
}

// RungIndex is rungFor's rule on the declared ladder: the smallest rung whose memory holds the
// requirement, the top rung when none does, and 0 (the smallest rung) for a requirement of 0.
func RungIndex(ladder []runtime.WorkspaceSlot, memBytes int64) int {
	want := memBytes / mib
	for i, s := range ladder {
		if want <= s.MemMiB {
			return i
		}
	}
	return len(ladder) - 1
}

// classUsable: the class is declared by the deployment and allowed for the tenant, the same two
// tests resolveSlotClass applies to a stored class.
func classUsable(p runtime.WorkspaceSizing, pol Policy, id string) bool {
	if len(p.SlotClasses) == 0 {
		return id == ""
	}
	if !slices.ContainsFunc(p.SlotClasses, func(c runtime.WorkspaceSlotClass) bool { return c.ID == id }) {
		return false
	}
	return len(pol.AllowedClasses) == 0 || slices.Contains(pol.AllowedClasses, id)
}

// allows reports whether a rung is within every bound a boost must respect: the tenant's and the
// deployment's memory maximum (resolveWorkspaceSize's clamps) and the highest rung the tenant admin
// allowed for a boost.
func (pol Policy) allows(s runtime.WorkspaceSlot) bool {
	b := s.MemMiB * mib
	if pol.TenantMaxMem > 0 && b > pol.TenantMaxMem {
		return false
	}
	if pol.DeploymentMaxMem > 0 && b > pol.DeploymentMaxMem {
		return false
	}
	return pol.MaxMemMiB <= 0 || s.MemMiB <= pol.MaxMemMiB
}

// DeclaresRung: some declared class has a rung of exactly this memory.
func DeclaresRung(p runtime.WorkspaceSizing, memMiB int64) bool {
	has := func(l []runtime.WorkspaceSlot) bool {
		return slices.ContainsFunc(l, func(s runtime.WorkspaceSlot) bool { return s.MemMiB == memMiB })
	}
	if len(p.SlotClasses) == 0 {
		return has(p.Slots)
	}
	return slices.ContainsFunc(p.SlotClasses, func(c runtime.WorkspaceSlotClass) bool { return has(c.Slots) })
}

// Bigger: restarting would land on a bigger box than the one running. A box of another class is
// a different machine (and maybe architecture), so a class change counts even at equal memory.
func Bigger(next, running *Box) bool {
	return next.MemMiB > running.MemMiB || (next.MemMiB == running.MemMiB && next.Class != running.Class)
}
