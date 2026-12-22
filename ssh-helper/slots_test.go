package main

import (
	"os"
	"strings"
	"testing"
)

// putOwner, putPin and dropClaim set the store up as an interrupted or older helper left it.
func putOwner(t *testing.T, a *app, alias, origin, membership string) {
	t.Helper()
	rel, err := a.store.lockKnownHosts(0)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	if err := a.store.setOwnerLocked(alias, owner{origin: origin, membership: membership}, "", nil); err != nil {
		t.Fatal(err)
	}
}

func putPin(t *testing.T, a *app, alias, key string) {
	t.Helper()
	if err := a.store.pin(alias, key, nil); err != nil {
		t.Fatal(err)
	}
}

func revokedCount(f *fakeServer) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.revoked {
		if r {
			n++
		}
	}
	return n
}

func TestTheClaimHolderComesBackToThePrimaryAfterLogout(t *testing.T) {
	for _, withOther := range []bool{false, true} {
		f, a := tenantServer(t, "team-a", "team-b")
		loginAs(t, a, f, "")
		first := setOf(a, f.origin).primary().rec
		if withOther {
			loginAs(t, a, f, "team-b")
		}
		if rc := a.runArgs("logout", f.origin, "--tenant", "team-a"); rc != 0 {
			t.Fatal(rc)
		}
		// Signing in again for A, with no selector when nothing else is here, else with one.
		if withOther {
			loginAs(t, a, f, "team-a")
		} else {
			loginAs(t, a, f, "")
		}
		again := setOf(a, f.origin).primary()
		if !again.hasRecord() || again.rec.Membership != first.Membership || again.rec.Alias != first.Alias || !again.usable {
			t.Fatalf("withOther=%v: A did not come back to the primary: %+v", withOther, again)
		}
		if again.slot.keyPath() != a.store.primarySlot(f.origin).keyPath() {
			t.Fatal("the key path changed")
		}
	}
}

func TestAnotherTenantGoesToTenantsWhenTheClaimNamesSomeoneElse(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	loginAs(t, a, f, "team-b")
	set := setOf(a, f.origin)
	b := set.bySlug("team-b")
	if b == nil || b.slot.primary || set.primary().hasRecord() {
		t.Fatalf("B must be in tenants/ while the claim names A: %+v", b)
	}
	if set.claim.PrimaryTenant != "team-a" {
		t.Fatalf("claim moved: %+v", set.claim)
	}
}

func TestAStoreThatContradictsItselfPlacesNothingAndRevokesTheDevice(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	// The claim names A, the owner line of the origin-only alias names someone else.
	putOwner(t, a, hostAlias(f.origin), f.origin, "mem_other")
	revoked := revokedCount(f)
	rc := a.runArgs("login", f.origin, "--tenant", "team-b")
	if rc == 0 || !strings.Contains(a.errs().String(), "contradicts") || revokedCount(f) != revoked+1 {
		t.Fatalf("rc=%d revoked %d->%d stderr=%s", rc, revoked, revokedCount(f), a.errs())
	}
	if setOf(a, f.origin).bySlug("team-b") != nil {
		t.Fatal("B was stored")
	}
}

func TestAnUnownedPinDecidesTheSlotByTheWorkspaceKey(t *testing.T) {
	for name, tc := range map[string]struct {
		pin      func(f *fakeServer) string
		hostSt   string
		wantPrim bool
		wantFail bool
	}{
		"same key goes to the primary": {pin: func(f *fakeServer) string { return f.hostKey }, hostSt: "trusted", wantPrim: true},
		"another key goes to tenants":  {pin: func(f *fakeServer) string { return testHostKey(t) }, hostSt: "trusted"},
		"no answer fails the login":    {pin: func(f *fakeServer) string { return f.hostKey }, hostSt: "never", wantFail: true},
		"held cannot confirm":          {pin: func(f *fakeServer) string { return f.hostKey }, hostSt: "held", wantFail: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := tenantServer(t, "team-a")
			pin := tc.pin(f)
			if err := a.store.ensureDirs(""); err != nil {
				t.Fatal(err)
			}
			putPin(t, a, hostAlias(f.origin), pin) // a pin left by 0.1.x: no owner line, no claim
			f.mu.Lock()
			f.hostSt = tc.hostSt
			f.mu.Unlock()
			revoked := revokedCount(f)
			rc := a.runArgs("login", f.origin)
			if tc.wantFail {
				if rc == 0 || revokedCount(f) != revoked+1 || len(setOf(a, f.origin).devices()) != 0 {
					t.Fatalf("rc=%d revoked %d->%d", rc, revoked, revokedCount(f))
				}
				return
			}
			if rc != 0 {
				t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
			}
			set := setOf(a, f.origin)
			v := set.bySlug("team-a")
			if tc.wantPrim != v.slot.primary {
				t.Fatalf("primary=%v, want %v", v.slot.primary, tc.wantPrim)
			}
			if got, _, _ := a.store.pinned(hostAlias(f.origin)); got != pin {
				t.Fatal("the old pin was touched")
			}
			if tc.wantPrim && (set.claim == nil || !v.usable) {
				t.Fatalf("claim=%+v usable=%v", set.claim, v.usable)
			}
			if !tc.wantPrim && set.claim != nil {
				t.Fatalf("a device in tenants/ must not write the claim: %+v", set.claim)
			}
		})
	}
}

func TestAClaimHolderWithAnUnownedPinThatDoesNotMatchIsStoredButNotUsedUntilTrust(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	first := setOf(a, f.origin).primary().rec
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	// An interrupted migration: the pin stays, its owner line is gone, and the key it holds is not
	// the Workspace's key.
	rel, _ := a.store.lockKnownHosts(0)
	lines, _, _, _ := a.store.pinnedLines("")
	_ = a.store.writeKnownLocked(dropOwner(lines, first.Alias))
	rel()
	old, _, _ := a.store.pinned(first.Alias)
	rel, _ = a.store.lockKnownHosts(0)
	rotated := testHostKey(t)
	_ = a.store.pinLocked(first.Alias, rotated, &old)
	rel()

	loginAs(t, a, f, "") // exits 0 and says what is left
	set := setOf(a, f.origin)
	p := set.primary()
	if !p.hasRecord() || p.usable || !strings.Contains(a.out().String(), "trust") {
		t.Fatalf("primary usable=%v out=%s", p.usable, a.out())
	}
	if _, has := set.owners[first.Alias]; has {
		t.Fatal("an owner line was written without a confirmed key")
	}
	// Plain trust sees a different key, and writes neither the pin nor the owner line.
	if rc := a.runArgs("trust", f.origin); rc == 0 {
		t.Fatal("trust must refuse a different key without --replace")
	}
	if got, _, _ := a.store.pinned(first.Alias); got != rotated {
		t.Fatal("the pin changed")
	}
	if _, has := setOf(a, f.origin).owners[first.Alias]; has {
		t.Fatal("an owner line was written by a refused trust")
	}
	// trust --replace names the offered fingerprint; the pin and the owner line go in together.
	if rc := a.runArgs("trust", f.origin, "--replace", fingerprintOfLine(f.hostKey)); rc != 0 {
		t.Fatalf("rc=%d stderr=%s out=%s", rc, a.stderr, a.out())
	}
	if got, _, _ := a.store.pinned(first.Alias); got != f.hostKey {
		t.Fatal("the pin was not replaced")
	}
	if p := setOf(a, f.origin).primary(); !p.usable {
		t.Fatalf("still not usable: %s", p.problem)
	}
}

func TestOwnerlessPinOfANonClaimHolderIsNotAdopted(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")
	b := setOf(a, f.origin).bySlug("team-b")
	rel, _ := a.store.lockKnownHosts(0)
	lines, _, _, _ := a.store.pinnedLines("")
	_ = a.store.writeKnownLocked(dropOwner(lines, b.rec.Alias))
	rel()
	if rc := a.runArgs("trust", f.origin, "--tenant", "team-b"); rc == 0 {
		t.Fatalf("a pinned alias without an owner must not be adopted by a tenant that is not the claim holder\n%s", a.out())
	}
}

func TestAnInterruptedLoginLeavesAKeyWithNoRecordAndTheNextLoginConverges(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	// An orphan: a key in B's slot with no record, as an interrupted login leaves it.
	_, priv, _ := newTestKey(t)
	sd := a.store.tenantSlot(f.origin, "team-b", "mem_unknown")
	if err := a.store.ensureSlotDir(sd); err != nil {
		t.Fatal(err)
	}
	if err := a.store.writeKey(sd, priv); err != nil {
		t.Fatal(err)
	}
	// The key is not a device: nothing uses it, and another tenant's login is not blocked.
	if rc := a.runArgs("trust", f.origin, "--tenant", "team-b"); rc == 0 {
		t.Fatal("an orphan must not be used")
	}
	loginAs(t, a, f, "team-b")
	if b := setOf(a, f.origin).bySlug("team-b"); b == nil || !b.usable {
		t.Fatalf("team-b = %+v", b)
	}
}

func TestATenantFolderOfAnotherBindingIsNeverReplaced(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	mem := f.tenants["team-b"]
	sd := a.store.tenantSlot(f.origin, "team-b", mem)
	if err := a.store.ensureSlotDir(sd); err != nil {
		t.Fatal(err)
	}
	// slot.json names another membership but the same folder (the 8 hex digits collided).
	if err := a.store.writeSlotMeta(sd, slotMeta{Origin: f.origin, Membership: "mem_collider", Slug: "team-b"}); err != nil {
		t.Fatal(err)
	}
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 || revokedCount(f) != revoked+1 {
		t.Fatalf("rc=%d revoked %d->%d stderr=%s", rc, revoked, revokedCount(f), a.errs())
	}
	if m, _ := a.store.readSlotMeta(sd); m == nil || m.Membership != "mem_collider" {
		t.Fatalf("slot.json was replaced: %+v", m)
	}
}

func TestATenantAliasPinnedWithNoOwnerIsACollision(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	al := tenantAlias(f.origin, "team-b", f.tenants["team-b"])
	putPin(t, a, al, f.hostKey)
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 || revokedCount(f) != revoked+1 {
		t.Fatalf("rc=%d revoked %d->%d", rc, revoked, revokedCount(f))
	}
	if got, _, _ := a.store.pinned(al); got != f.hostKey {
		t.Fatal("the pin was changed")
	}
}

func TestAMembershipThatIsHereUnderAnotherNameIsNotAddedTwice(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	// The server now calls the same membership by another slug (a renamed tenant).
	f.mu.Lock()
	f.tenants["team-renamed"] = f.tenants["team-a"]
	f.mu.Unlock()
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-renamed"); rc == 0 || revokedCount(f) != revoked+1 {
		t.Fatalf("rc=%d revoked %d->%d stderr=%s", rc, revoked, revokedCount(f), a.errs())
	}
	if n := len(setOf(a, f.origin).devices()); n != 1 {
		t.Fatalf("%d devices", n)
	}
}

func TestUninstallRevokesEveryTenantAndRemovesTheirFiles(t *testing.T) {
	f, a, pa, pb := twoTenants(t)
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if !f.isRevoked(pa.rec.DeviceID) || !f.isRevoked(pb.rec.DeviceID) {
		t.Fatal("not every device was revoked")
	}
	for _, name := range []string{"key", "device.json", "slot.json", "origin.json"} {
		if left := filesNamed(t, a.store.root, name); len(left) != 0 {
			t.Errorf("%s left: %v", name, left)
		}
	}
	if _, err := os.Stat(a.store.knownHostsPath()); err == nil {
		t.Error("known_hosts was kept")
	}
}

func TestUninstallStopsBeforeSharedFilesWhenASlotIsBusy(t *testing.T) {
	f, a, _, pb := twoTenants(t)
	hold, err := a.store.lockSlot(pb.slot, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	rc := a.runArgs("uninstall")
	if rc == 0 {
		t.Fatal("uninstall must say that a slot was busy")
	}
	if _, err := os.Stat(a.store.knownHostsPath()); err != nil {
		t.Fatal("known_hosts was removed although a slot was busy")
	}
	if b := setOf(a, f.origin).bySlug("team-b"); b == nil {
		t.Fatal("the busy slot's device was removed")
	}
}
