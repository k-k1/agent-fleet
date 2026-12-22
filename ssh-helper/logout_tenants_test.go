package main

import (
	"os"
	"strings"
	"testing"
)

func TestLogoutOfOneTenantRevokesThatDeviceOnly(t *testing.T) {
	f, a, pa, pb := twoTenants(t)
	if rc := a.runArgs("logout", f.origin, "--tenant", "team-b"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if !f.isRevoked(pb.rec.DeviceID) || f.isRevoked(pa.rec.DeviceID) {
		t.Fatal("the wrong device was revoked")
	}
	set := setOf(a, f.origin)
	if set.bySlug("team-b") != nil || set.bySlug("team-a") == nil {
		t.Fatal("the wrong device was removed")
	}
	// The pin, the owner line and the claim stay; so do the lock and slot.json of the tenant folder.
	if _, has, _ := a.store.pinned(pb.rec.Alias); !has {
		t.Error("the pin was removed")
	}
	if _, has := set.owners[pb.rec.Alias]; !has {
		t.Error("the owner line was removed")
	}
	if set.claim == nil {
		t.Error("the claim was removed")
	}
	if _, err := os.Stat(pb.slot.metaPath()); err != nil {
		t.Error("slot.json was removed")
	}
	if _, err := os.Stat(pb.slot.keyPath()); err == nil {
		t.Error("the key was kept")
	}
}

func TestLogoutWithSeveralDevicesAndNoTerminalListsThemAndRevokesNothing(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	rc := a.runArgs("logout")
	msg := a.errs().String()
	if rc != exitUsage || !strings.Contains(msg, f.origin+" --tenant team-a") || !strings.Contains(msg, f.origin+" --tenant team-b") {
		t.Fatalf("rc=%d stderr=%s", rc, msg)
	}
	if revokedCount(f) != 0 {
		t.Fatal("something was revoked")
	}
}

func TestLogoutInATerminalAsksWhichDevice(t *testing.T) {
	f, a, pa, pb := twoTenants(t)
	a.interactive = true
	a.stdin = strings.NewReader("2\n")
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	// The list is ordered by folder name; whichever was chosen is the only one revoked.
	if revokedCount(f) != 1 || f.isRevoked(pa.rec.DeviceID) == f.isRevoked(pb.rec.DeviceID) {
		t.Fatalf("revoked %d", revokedCount(f))
	}
	if !strings.Contains(a.out().String(), "1) ") || !strings.Contains(a.out().String(), "2) ") {
		t.Fatalf("no numbered list:\n%s", a.out())
	}
}

func TestACancelledChoiceChangesNothing(t *testing.T) {
	for _, in := range []string{"\n", "q\n", "9\n", "x\n"} {
		f, a, _, _ := twoTenants(t)
		a.interactive = true
		a.stdin = strings.NewReader(in)
		if rc := a.runArgs("logout", f.origin); rc != exitUsage || revokedCount(f) != 0 {
			t.Fatalf("input %q: rc=%d revoked=%d", in, rc, revokedCount(f))
		}
	}
}

func TestAKeyWithNoRecordIsRemovedByItsFingerprintAndAsksNoServer(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	_, priv, _ := newTestKey(t)
	sd := a.store.tenantSlot(f.origin, "team-c", "mem_c")
	if err := a.store.ensureSlotDir(sd); err != nil {
		t.Fatal(err)
	}
	if err := a.store.writeKey(sd, priv); err != nil {
		t.Fatal(err)
	}
	fp, _ := a.store.keyFingerprint(sd)
	// It is listed with the other devices, as a key with no record.
	if rc := a.runArgs("logout"); rc != exitUsage || !strings.Contains(a.errs().String(), f.origin+" --fingerprint "+fp) {
		t.Fatalf("rc=%d stderr=%s", rc, a.errs())
	}
	n := len(f.requests(""))
	if rc := a.runArgs("logout", f.origin, "--fingerprint", fp); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if _, err := os.Stat(sd.keyPath()); err == nil {
		t.Fatal("the key is still there")
	}
	if len(f.requests("")) != n {
		t.Fatal("removing a key with no record asked the server")
	}
}

func TestASelectedOrphanIsFixedToTheSlotItWasListedIn(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	_, priv, _ := newTestKey(t)
	sd := a.store.tenantSlot(f.origin, "team-c", "mem_c")
	if err := a.store.ensureSlotDir(sd); err != nil {
		t.Fatal(err)
	}
	if err := a.store.writeKey(sd, priv); err != nil {
		t.Fatal(err)
	}
	cs, err := a.collect(f.origin, pickOpts{manage: true})
	if err != nil {
		t.Fatal(err)
	}
	var orphan candidate
	for _, c := range cs {
		if c.v.state == stOrphan {
			orphan = c
		}
	}
	if orphan.v == nil {
		t.Fatal("no orphan listed")
	}
	// Swapped while the member was choosing: another key under the same folder.
	_, other, _ := newTestKey(t)
	if err := a.store.writeKey(sd, other); err != nil {
		t.Fatal(err)
	}
	if _, err := a.recheck(orphan); err == nil || !strings.Contains(err.Error(), "changed while you were choosing") {
		t.Fatalf("recheck err = %v", err)
	}
}

func TestTheSameFingerprintInTwoSlotsRemovesNothingAutomatically(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	_, priv, _ := newTestKey(t)
	var fp string
	for _, m := range []string{"mem_c", "mem_d"} {
		sd := a.store.tenantSlot(f.origin, "team-x", m)
		if err := a.store.ensureSlotDir(sd); err != nil {
			t.Fatal(err)
		}
		if err := a.store.writeKey(sd, priv); err != nil {
			t.Fatal(err)
		}
		fp, _ = a.store.keyFingerprint(sd)
	}
	rc := a.runArgs("logout", f.origin, "--fingerprint", fp)
	// Two slots show the fingerprint: the command stops as a choice (no terminal), and removes nothing.
	if rc == 0 {
		t.Fatal("must not remove either automatically")
	}
	if len(filesNamed(t, a.store.root, "key")) < 4 {
		t.Fatal("a key was removed")
	}
}
