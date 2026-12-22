package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A store written by helper 0.1.x is already a valid store: the same key, fingerprint, device id,
// alias and blocks keep working, and the only writes are the label and the claim (ADR 0152
// addendum 2026-12-22, "Store layout and migration").

// oldStore builds what 0.1.x leaves on disk, from literals and not from this binary's own writers:
// one unlabelled device in the address's folder, its pin, and no epoch, claim or owner line. The
// names follow the 0.1.x rules, written out here again: a bug in this binary's name functions then
// shows as a store it cannot read.
func oldStore(t *testing.T) (*fakeServer, *app, device) {
	t.Helper()
	f := newFake(t, false) // a server that does not label, as 0.1.x's server did not
	a, _, _ := testApp(t, f)
	host := strings.TrimPrefix(strings.TrimPrefix(f.origin, "https://"), "http://")
	sum := sha256.Sum256([]byte(f.origin))
	h8 := hex.EncodeToString(sum[:4])
	alias := "af-ssh-" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '-'
	}, host) + "-" + h8
	folder := filepath.Join(a.store.root, "origins", strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, host)+"-"+h8)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := newTestKey(t)
	keyPEM, err := encodeKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	fp := fingerprintOf(sshKeyBlobTest(pub))
	record := `{
  "origin": "` + f.origin + `",
  "device_id": "dev_from_0_1_x",
  "name": "old-laptop",
  "fingerprint": "` + fp + `",
  "alias": "` + alias + `",
  "created": "2026-12-01T09:30:00Z"
}
`
	for path, body := range map[string]string{
		filepath.Join(folder, "key"):         string(keyPEM),
		filepath.Join(folder, "device.json"): record,
		a.store.knownHostsPath():             alias + " " + f.hostKey + "\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.mu.Lock()
	f.devices["dev_from_0_1_x"] = pub
	f.mu.Unlock()
	d, err := a.store.loadDevice(f.origin)
	if err != nil {
		t.Fatalf("the literal 0.1.x record is not read by this binary: %v", err)
	}
	if d.Membership != "" || len(filesNamed(t, a.store.root, "origin.json")) != 0 {
		t.Fatal("the fixture carries labels")
	}
	return f, a, d
}

// oldBlock is the block 0.1.x wrote for the address, as text: the line order, the quoting and every
// option, with the three paths of this computer filled in.
func oldBlock(f *fakeServer, a *app, d device) string {
	return strings.NewReplacer("EXE", a.exe, "ORIGIN", f.origin, "KEY", a.store.primarySlot(f.origin).keyPath(),
		"KH", a.store.knownHostsPath(), "ALIAS", d.Alias).Replace(`# >>> af-ssh-helper af-workspace >>>
Host af-workspace
  User dev
  ProxyCommand 'EXE' connect 'ORIGIN'
  IdentityFile "KEY"
  IdentitiesOnly yes
  HostKeyAlias ALIAS
  UserKnownHostsFile "KH"
  GlobalKnownHostsFile "KH"
  StrictHostKeyChecking yes
  UpdateHostKeys no
  VerifyHostKeyDNS no
  CheckHostIP no
  KnownHostsCommand none
Host *
# <<< af-ssh-helper af-workspace <<<
`)
}

// upgradeServer makes the server label its devices from now on, the old device as team-a.
func upgradeServer(f *fakeServer, d device) {
	f.withTenants("team-a", "team-b")
	f.mu.Lock()
	f.devTenant[d.DeviceID] = "team-a"
	f.mu.Unlock()
}

func TestMigrationLabelsAnOldStoreInPlace(t *testing.T) {
	f, a, d := oldStore(t)
	keyBefore := readFile(t, a.store.primarySlot(f.origin).keyPath())
	pinBefore, _, _ := a.store.pinned(d.Alias)
	upgradeServer(f, d)

	if rc := a.runArgs("trust", f.origin); rc != 0 {
		t.Fatalf("trust rc=%d stderr=%s", rc, a.stderr)
	}
	set := setOf(a, f.origin)
	p := set.primary()
	if p == nil || !p.usable || p.rec.Tenant != "team-a" || p.rec.Membership == "" {
		t.Fatalf("not labelled in place: %+v", p)
	}
	if p.rec.DeviceID != d.DeviceID || p.rec.Fingerprint != d.Fingerprint || p.rec.Alias != d.Alias || !p.rec.Created.Equal(d.Created) {
		t.Fatalf("the device changed: %+v vs %+v", p.rec, d)
	}
	if got := readFile(t, a.store.primarySlot(f.origin).keyPath()); got != keyBefore {
		t.Fatal("the key file was rewritten")
	}
	if got, _, _ := a.store.pinned(d.Alias); got != pinBefore {
		t.Fatal("the pin changed")
	}
	if set.claim == nil || set.claim.PrimaryMembership != p.rec.Membership || set.claim.PrimaryTenant != "team-a" {
		t.Fatalf("claim = %+v", set.claim)
	}
	if o := set.owners[d.Alias]; o.membership != p.rec.Membership || o.origin != f.origin {
		t.Fatalf("owner = %+v", o)
	}
	if _, err := a.store.readEpoch(); err != nil {
		t.Fatalf("no epoch: %v", err)
	}
	// Nothing moved: the primary is still in the address's folder.
	if p.slot.dir != filepath.Dir(a.store.primarySlot(f.origin).keyPath()) {
		t.Fatal("the primary moved")
	}
}

func TestAnOldBlockKeepsWorkingBeforeAndAfterTheMigration(t *testing.T) {
	f, a, d := oldStore(t)
	cfg, _ := a.sshConfigPath()
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	old := oldBlock(f, a, d)
	if err := os.WriteFile(cfg, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	// For an unlabelled device this binary writes today's block exactly: config finds it already there.
	if rc := a.runArgs("config", f.origin, "--write", "--yes"); rc != 0 || !strings.Contains(a.out().String(), "already has this block") {
		t.Fatalf("config rc=%d stderr=%s out=%s", rc, a.errs(), a.out())
	}
	if got := readFile(t, cfg); got != old {
		t.Fatalf("the old block changed:\n%s", got)
	}
	// The old block's ProxyCommand is `connect <origin>`: it reaches the device before and after.
	if rc := connectOnce(t, a, f.origin, "hi\r\n"); rc != 0 {
		t.Fatalf("connect before: rc=%d stderr=%s", rc, a.stderr)
	}
	upgradeServer(f, d)
	if rc := a.runArgs("trust", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	if got := readFile(t, cfg); got != old {
		t.Fatal("trust touched the ssh config")
	}
	if rc := connectOnce(t, a, f.origin, "hi\r\n"); rc != 0 {
		t.Fatalf("connect after: rc=%d stderr=%s", rc, a.stderr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.streamed) != 2 || f.streamed[0] != d.DeviceID || f.streamed[1] != d.DeviceID {
		t.Fatalf("streams = %v", f.streamed)
	}
}

func TestAnOldStoreTakesASecondTenantWithoutLoggingInAgain(t *testing.T) {
	f, a, d := oldStore(t)
	upgradeServer(f, d)
	loginAs(t, a, f, "team-b")
	set := setOf(a, f.origin)
	if p := set.primary(); p.rec.DeviceID != d.DeviceID || !p.usable {
		t.Fatal("the old device was replaced")
	}
	if b := set.bySlug("team-b"); b == nil || b.slot.primary || !b.usable {
		t.Fatalf("team-b = %+v", b)
	}
}

func TestADeviceFromAnOldLoginNextToAClaimIsQuarantined(t *testing.T) {
	f, a, d := oldStore(t)
	upgradeServer(f, d)
	if rc := a.runArgs("trust", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatalf("logout rc=%d", rc)
	}
	// A 0.1.x helper signs in again for another tenant: an unlabelled device in the folder.
	plantOldDevice(t, f, a)

	set := setOf(a, f.origin)
	p := set.primary()
	if p.state != stQuarantined || p.usable {
		t.Fatalf("primary = state %v usable %v", p.state, p.usable)
	}
	streams := len(f.streamed)
	if rc := connectOnce(t, a, f.origin, "x\r\n"); rc != exitNotReady || len(f.streamed) != streams {
		t.Fatalf("connect rc=%d streams %d->%d: a quarantined device must never connect", rc, streams, len(f.streamed))
	}
	for _, cmd := range []string{"trust", "config"} {
		if rc := a.runArgs(cmd, f.origin); rc == 0 {
			t.Errorf("%s offered a quarantined device", cmd)
		}
	}
	// logout removes it, and revokes it (it has a record).
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatalf("logout rc=%d stderr=%s", rc, a.stderr)
	}
	if len(set.devices()) == 0 || len(setOf(a, f.origin).devices()) != 0 {
		t.Fatal("the quarantined device was not removed")
	}
}

// plantOldDevice writes what a 0.1.x `login` leaves in the address's folder, and registers its key
// with the fake server.
func plantOldDevice(t *testing.T, f *fakeServer, a *app) device {
	t.Helper()
	pub, priv, _ := newTestKey(t)
	d := device{Origin: f.origin, DeviceID: "dev_old_" + randHex(4), Name: "old-box", Alias: hostAlias(f.origin),
		Fingerprint: fingerprintOf(sshKeyBlobTest(pub)), Created: a.now().UTC()}
	f.mu.Lock()
	f.devices[d.DeviceID] = pub
	f.mu.Unlock()
	if err := a.store.saveDevice(d, priv); err != nil {
		t.Fatal(err)
	}
	return d
}
