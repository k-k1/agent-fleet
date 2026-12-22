package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// --- the host-key answer must name the device's own membership ------------------------------

func setHostLabel(f *fakeServer, membership, tenant string) {
	f.mu.Lock()
	f.hostLabel = &[2]string{membership, tenant}
	f.mu.Unlock()
}

func TestTrustWritesNothingWhenTheAnswerNamesAnotherMembership(t *testing.T) {
	for _, state := range []string{"trusted", "held", "never"} {
		t.Run(state, func(t *testing.T) {
			f, a := tenantServer(t, "team-a", "team-b")
			loginAs(t, a, f, "")
			pa := setOf(a, f.origin).primary()
			// Nothing is pinned yet, so a trusted answer would be pinned for team-a.
			rel, _ := a.store.lockKnownHosts(0)
			lines, _, _, _ := a.store.pinnedLines("")
			var kept []string
			for _, l := range lines {
				if !strings.Contains(l, pa.rec.Alias+" ssh-ed25519") {
					kept = append(kept, l)
				}
			}
			_ = a.store.writeKnownLocked(kept)
			rel()
			f.mu.Lock()
			f.hostSt = state
			f.mu.Unlock()
			setHostLabel(f, f.tenants["team-b"], "team-b")
			before := readFile(t, a.store.knownHostsPath())
			rc := a.runArgs("trust", f.origin)
			if rc != exitFailed || !strings.Contains(a.errs().String(), "another membership") {
				t.Fatalf("rc=%d stderr=%s", rc, a.errs())
			}
			if got := readFile(t, a.store.knownHostsPath()); got != before {
				t.Fatalf("known_hosts changed:\n%s", got)
			}
		})
	}
}

func TestLoginDoesNotPinAKeyAnsweredForAnotherMembershipAndSaysWhy(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	setHostLabel(f, f.tenants["team-b"], "team-b")
	rc := a.runArgs("login", f.origin, "--tenant", "team-a")
	if rc != exitFailed || !strings.Contains(a.errs().String(), "another membership") {
		t.Fatalf("login rc=%d stderr=%s: it must end 1 with the reason", rc, a.errs())
	}
	// The registered device is kept, and nothing is pinned.
	set := setOf(a, f.origin)
	p := set.primary()
	if p == nil || !p.hasRecord() || revokedCount(f) != 0 {
		t.Fatalf("the device was not kept: %+v, revoked %d", p, revokedCount(f))
	}
	if _, has, _ := a.store.pinned(p.rec.Alias); has {
		t.Fatal("a key answered for another membership was pinned")
	}
	if strings.Contains(a.out().String(), "Pinned the Workspace's host key") {
		t.Fatalf("said it pinned:\n%s", a.out())
	}
}

func TestLoginRefusesWhenTheUnownedPinCannotBeTiedToThisMembership(t *testing.T) {
	f, a := tenantServer(t, "team-a")
	if err := a.store.ensureDirs(""); err != nil {
		t.Fatal(err)
	}
	putPin(t, a, hostAlias(f.origin), f.hostKey) // a pin left by 0.1.x, no owner, no claim
	setHostLabel(f, "mem_other", "team-a")
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-a"); rc == 0 || revokedCount(f) != revoked+1 {
		t.Fatalf("rc=%d revoked %d->%d stderr=%s", rc, revoked, revokedCount(f), a.errs())
	}
	if len(setOf(a, f.origin).devices()) != 0 {
		t.Fatal("the device was stored on an answer for another membership")
	}
}

func TestATenantRenamedOnTheServerOnlyChangesTheTenantName(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")
	b := setOf(a, f.origin).bySlug("team-b")
	setHostLabel(f, b.rec.Membership, "team-bee")
	// The answer is for this membership under a new name; the other tenant's answer is not asked.
	if rc := a.runArgs("trust", f.origin, "--tenant", "team-b"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.errs())
	}
	b2 := setOf(a, f.origin).byMembership(b.rec.Membership)
	if b2 == nil || b2.rec.Tenant != "team-bee" || b2.rec.Slot != "team-b" || b2.rec.Alias != b.rec.Alias || b2.slot.dir != b.slot.dir {
		t.Fatalf("after the rename: %+v", b2)
	}
	if !b2.usable {
		t.Fatalf("the renamed device is not usable: %s", b2.problem)
	}
	// Both names select it; the Host name and the folder keep the slot.
	for _, name := range []string{"team-b", "team-bee"} {
		if rc := a.runArgs("config", f.origin, "--tenant", name); rc != 0 || !strings.Contains(a.out().String(), "Host af-workspace-team-b\n") {
			t.Fatalf("config --tenant %s: rc=%d stderr=%s", name, rc, a.errs())
		}
		a.out().Reset()
	}
}

// --- the writes that follow a wait check the store they started in ---------------------------

// removeEpoch is what an uninstall does to the token while a command waits.
func removeEpoch(t *testing.T, a *app) func() {
	return func() {
		if err := os.Remove(a.store.epochPath()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTrustWritesNoLabelWhenTheEpochWentWhileTheWorkspaceWasNeverStarted(t *testing.T) {
	f, a, d := oldStore(t)
	upgradeServer(f, d)
	f.mu.Lock()
	f.hostSt = "never"
	f.mu.Unlock()
	a.afterFetch = removeEpoch(t, a)
	if rc := a.runArgs("trust", f.origin); rc == 0 {
		t.Fatal("trust must not succeed")
	}
	p := setOf(a, f.origin)
	if p.primary().rec.Membership != "" || p.claim != nil || len(filesNamed(t, a.store.root, "origin.json")) != 0 {
		t.Fatalf("a label or a claim was written after the epoch was gone: %+v", p.primary().rec)
	}
	if !strings.Contains(a.errs().String(), "epoch") && !strings.Contains(a.errs().String(), "reset") && !strings.Contains(a.errs().String(), "changed") {
		t.Fatalf("stderr = %s", a.errs())
	}
}

func TestConfigWritesNoLabelWhenTheEpochWentWhileTheLabelWasAsked(t *testing.T) {
	f, a, d := oldStore(t)
	upgradeServer(f, d)
	a.afterFetch = removeEpoch(t, a)
	if rc := a.runArgs("config", f.origin, "--tenant", "team-a"); rc == 0 {
		t.Fatal("config must not succeed")
	}
	if setOf(a, f.origin).primary().rec.Membership != "" {
		t.Fatal("a label was written after the epoch was gone")
	}
}

func TestLoginWritesNoLabelWhenTheEpochWentWhileTheLabelWasAsked(t *testing.T) {
	f, a, d := oldStore(t)
	upgradeServer(f, d)
	a.afterFetch = removeEpoch(t, a)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 {
		t.Fatal("login must not succeed")
	}
	if setOf(a, f.origin).primary().rec.Membership != "" {
		t.Fatal("a label was written after the epoch was gone")
	}
}

func TestTrustSignsAsTheDeviceThatWasChosen(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")
	// Between the choice and the first read under the locks, team-b's record becomes another device's.
	a.afterSelect = func() {
		b := setOf(a, f.origin).bySlug("team-b")
		rec := b.rec
		rec.DeviceID, rec.Fingerprint = "dev_swapped", "SHA256:swapped"
		if err := a.store.writeRecord(b.slot, rec); err != nil {
			t.Fatal(err)
		}
	}
	n := len(f.requests(""))
	rc := a.runArgs("trust", f.origin, "--tenant", "team-b")
	if rc == 0 || !strings.Contains(a.errs().String(), "changed") || len(f.requests("")) != n {
		t.Fatalf("rc=%d requests %d->%d stderr=%s", rc, n, len(f.requests("")), a.errs())
	}
}

// readerFunc reads from a function, so a test can act at the moment a command reads its answer.
type readerFunc func(p []byte) (int, error)

func (r readerFunc) Read(p []byte) (int, error) { return r(p) }

func TestConfigWritesNoBlockWhenTheStoreWasResetWhileItAsked(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	a.interactive = true
	var once sync.Once
	a.stdin = readerFunc(func(p []byte) (int, error) {
		once.Do(func() { removeEpoch(t, a)() })
		return copy(p, "y\n"), io.EOF
	})
	cfg, _ := a.sshConfigPath()
	rc := a.runArgs("config", f.origin, "--tenant", "team-b", "--write")
	if rc == 0 {
		t.Fatalf("config wrote after the store was reset: %s", a.out())
	}
	if _, err := os.Stat(cfg); err == nil {
		t.Fatal("an ssh config was created")
	}
}

func TestConfigWritesNoBlockWhenTheDeviceWentWhileItAsked(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	a.interactive = true
	var once sync.Once
	a.stdin = readerFunc(func(p []byte) (int, error) {
		once.Do(func() {
			b := setOf(a, f.origin).bySlug("team-b")
			if err := os.Remove(b.slot.recordPath()); err != nil {
				t.Fatal(err)
			}
		})
		return copy(p, "y\n"), io.EOF
	})
	cfg, _ := a.sshConfigPath()
	if rc := a.runArgs("config", f.origin, "--tenant", "team-b", "--write"); rc == 0 {
		t.Fatal("config wrote a block for a device that is gone")
	}
	if _, err := os.Stat(cfg); err == nil {
		t.Fatal("an ssh config was created")
	}
}

// --- the epoch is switched in with the platform's replacement ---------------------------------

func TestUninstallRemovesNothingWhenEachStepOfTheEpochWriteFails(t *testing.T) {
	cases := map[string]func() func(){
		"replace": func() func() {
			old := epochReplace
			epochReplace = func(from, to string) error { return os.ErrPermission }
			return func() { epochReplace = old }
		},
		"read back": func() func() {
			old := epochReadBack
			epochReadBack = func(s *store) (string, error) { return strings.Repeat("0", 32), nil }
			return func() { epochReadBack = old }
		},
		"flush": func() func() {
			old := epochFlush
			epochFlush = func(string) error { return os.ErrPermission }
			return func() { epochFlush = old }
		},
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			f, a, pa, pb := twoTenants(t)
			epoch, _ := a.store.readEpoch()
			restore := breakIt()
			defer restore()
			if rc := a.runArgs("uninstall"); rc == 0 {
				t.Fatal("uninstall must stop")
			}
			if f.isRevoked(pa.rec.DeviceID) || f.isRevoked(pb.rec.DeviceID) {
				t.Fatal("a device was revoked although the epoch could not be replaced")
			}
			if len(setOf(a, f.origin).devices()) != 2 {
				t.Fatal("a device was removed")
			}
			if name == "replace" {
				if cur, _ := a.store.readEpoch(); cur != epoch {
					t.Fatalf("the epoch changed on a failed replace: %s", cur)
				}
			}
		})
	}
}

// --- the lock order and what login leaves behind ----------------------------------------------

func TestLoginTakesATenantSlotLockBeforeKnownHostsLock(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	var mu sync.Mutex
	var khHeld bool
	var violated []string
	lockObserver = func(path string, held bool) {
		mu.Lock()
		defer mu.Unlock()
		base := filepath.Base(path)
		switch {
		case base == "known_hosts.lock":
			khHeld = held
		case base == "login.lock" && held && khHeld:
			violated = append(violated, path)
		}
	}
	defer func() { lockObserver = nil }()
	loginAs(t, a, f, "team-b")
	mu.Lock()
	defer mu.Unlock()
	if len(violated) != 0 {
		t.Fatalf("a login.lock was taken while known_hosts.lock was held: %v", violated)
	}
}

func TestLoginRefusesADamagedClaim(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	if err := os.WriteFile(a.store.claimPath(f.origin), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	opened := false
	a.openBrowser = func(string) error { opened = true; return nil }
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 || opened {
		t.Fatalf("rc=%d opened=%v: a damaged claim must stop the login before the browser", rc, opened)
	}
}

func TestLoginRefusesAClaimDamagedWhileTheBrowserWasOpen(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	inner := a.openBrowser
	a.openBrowser = func(page string) error {
		if err := os.WriteFile(a.store.claimPath(f.origin), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		return inner(page)
	}
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 || revokedCount(f) != revoked {
		t.Fatalf("rc=%d revoked %d->%d: nothing may be registered on a damaged claim", rc, revoked, revokedCount(f))
	}
	if len(setOf(a, f.origin).devices()) != 1 {
		t.Fatal("a device was stored")
	}
}

func TestLoginKeepsADamagedSlotJSONAndRevokesTheDevice(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	sd := a.store.tenantSlot(f.origin, "team-b", f.tenants["team-b"])
	if err := a.store.ensureSlotDir(sd); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sd.metaPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 || revokedCount(f) != revoked+1 {
		t.Fatalf("rc=%d revoked %d->%d stderr=%s", rc, revoked, revokedCount(f), a.errs())
	}
	if got := readFile(t, sd.metaPath()); got != "{broken" {
		t.Fatalf("slot.json was overwritten: %q", got)
	}
}

func TestAFailedLoginKeepsTheSlotJSONThatWasThereForThisBinding(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	sd := a.store.tenantSlot(f.origin, "team-b", f.tenants["team-b"])
	if err := a.store.ensureSlotDir(sd); err != nil {
		t.Fatal(err)
	}
	meta := slotMeta{Origin: f.origin, Membership: f.tenants["team-b"], Slug: "team-b"}
	if err := a.store.writeSlotMeta(sd, meta); err != nil {
		t.Fatal(err)
	}
	// A directory where the key goes: the key cannot be written, so the login fails after the slot.
	if err := os.Mkdir(sd.keyPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if rc := a.runArgs("login", f.origin, "--tenant", "team-b"); rc == 0 {
		t.Fatal("login must fail when the key cannot be written")
	}
	if m, err := a.store.readSlotMeta(sd); err != nil || m == nil || *m != meta {
		t.Fatalf("slot.json = %+v, %v: the rollback removed what was there before", m, err)
	}
}

// --- config asks only the address it was told about -------------------------------------------

func TestConfigWithATenantAndNoAddressAsksNoOtherAddress(t *testing.T) {
	old := newFake(t, false) // an address with a device that has no label
	a, _, _ := testApp(t, old)
	loginOK(t, a, old)
	lab := newFake(t, false).withTenants("team-a", "team-b")
	b, _, _ := testApp(t, lab)
	b.store, b.sshConfigPath = a.store, a.sshConfigPath
	loginAs(t, b, lab, "")
	loginAs(t, b, lab, "team-b")
	asked := len(old.requests(""))

	if rc := b.runArgs("config", "--tenant", "team-b"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, b.errs())
	}
	if len(old.requests("")) != asked {
		t.Fatal("config --tenant with no address signed a request to the other address")
	}
	if !strings.Contains(b.errs().String(), "1 device(s) without a label were not looked at") {
		t.Fatalf("the skipped device is not mentioned:\n%s", b.errs())
	}
	if !strings.Contains(b.out().String(), "af-workspace-team-b") {
		t.Fatalf("no block for team-b:\n%s", b.out())
	}
}

func TestConfigChecksTheTenantSpellingBeforeAskingAnyServer(t *testing.T) {
	f, a, d := oldStore(t)
	upgradeServer(f, d)
	n := len(f.requests(""))
	if rc := a.runArgs("config", f.origin, "--tenant", "Not A Slug"); rc != exitUsage || len(f.requests("")) != n {
		t.Fatalf("rc=%d requests %d->%d", rc, n, len(f.requests("")))
	}
}

// --- the block parser reads all of a ProxyCommand or none of it -------------------------------

func TestExistingTargetRejectsWhatItCannotReadWholly(t *testing.T) {
	block := func(tail string) string {
		return "# >>> af-ssh-helper n >>>\nHost n\n  ProxyCommand '/b/af-ssh-helper' connect 'https://af.example.com'" + tail + "\n# <<< af-ssh-helper n <<<\n"
	}
	bad := map[string]string{
		"a lone membership flag":      " --membership",
		"a membership with no value":  " --tenant 'team-a' --membership",
		"an unknown option":           " --tenant 'team-a' --colour 'red'",
		"a tenant twice":              " --tenant 'team-a' --tenant 'team-b'",
		"a slug that is not a slug":   " --tenant 'Team A' --membership 'mem_1'",
		"a membership with a slash":   " --tenant 'team-a' --membership 'mem/1'",
		"a stray word":                " extra",
		"an origin that is not valid": "",
	}
	for name, tail := range bad {
		src := block(tail)
		if name == "an origin that is not valid" {
			src = strings.Replace(src, "https://af.example.com", "ftp://x", 1)
		}
		if _, found, ok := existingTarget(src, "n"); !found || ok {
			t.Errorf("%s: found=%v ok=%v, want found and not readable", name, found, ok)
		}
	}
	tg, found, ok := existingTarget(block(" --tenant 'team-a' --membership 'mem_1'"), "n")
	if !found || !ok || tg.slug != "team-a" || tg.membership != "mem_1" {
		t.Fatalf("a block this helper writes: %+v %v %v", tg, found, ok)
	}
}

func TestConfigWarnsAboutAHandEditedBlockAndTellsTwoMembershipsOfOneSlugApart(t *testing.T) {
	f, a, pa, _ := twoTenants(t)
	cfg, _ := a.sshConfigPath()
	_ = os.MkdirAll(filepath.Dir(cfg), 0o700)
	// A block that kept only a trailing --membership flag.
	edited := "# >>> af-ssh-helper af-workspace >>>\nHost af-workspace\n  ProxyCommand '/b/af-ssh-helper' connect '" + f.origin + "' --membership\n# <<< af-ssh-helper af-workspace <<<\n"
	if err := os.WriteFile(cfg, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	a.out().Reset()
	if rc := a.runArgs("config", f.origin, "--tenant", "team-a", "--write", "--yes"); rc != 0 || !strings.Contains(a.out().String(), "cannot read") {
		t.Fatalf("rc=%d out:\n%s", rc, a.out())
	}
	// The same slug under another membership: the old and the new target must be told apart.
	old := proxyTarget{origin: f.origin, slug: "team-a", membership: "mem_old"}
	nw := proxyTarget{origin: f.origin, slug: "team-a", membership: pa.rec.Membership}
	if describeTarget(old) == describeTarget(nw) {
		t.Fatalf("both targets read %q", describeTarget(old))
	}
}

// --- config keeps the store from its last check to the write ---------------------------------

func TestConfigKeepsTheLocksFromTheLastCheckToTheWrite(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	var uninstallRC = -1
	a.beforeConfigWrite = func() {
		a.beforeConfigWrite = nil
		uninstallRC = a.runArgs("uninstall")
	}
	if rc := a.runArgs("config", f.origin, "--tenant", "team-b", "--write", "--yes"); rc != 0 {
		t.Fatalf("config rc=%d stderr=%s", rc, a.errs())
	}
	if uninstallRC == 0 || uninstallRC == -1 {
		t.Fatalf("an uninstall ran between config's last check and its write: rc=%d", uninstallRC)
	}
	if len(setOf(a, f.origin).devices()) != 2 {
		t.Fatal("a device was removed under config's feet")
	}
	cfg, _ := a.sshConfigPath()
	if !strings.Contains(readFile(t, cfg), "af-workspace-team-b") {
		t.Fatal("the block was not written")
	}
}

func TestConfigWritesNoBlockWhenTheSlotJSONWentWhileItAsked(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	a.interactive = true
	var once sync.Once
	a.stdin = readerFunc(func(p []byte) (int, error) {
		once.Do(func() {
			b := setOf(a, f.origin).bySlug("team-b")
			if err := os.Remove(b.slot.metaPath()); err != nil {
				t.Fatal(err)
			}
		})
		return copy(p, "y\n"), io.EOF
	})
	cfg, _ := a.sshConfigPath()
	if rc := a.runArgs("config", f.origin, "--tenant", "team-b", "--write"); rc == 0 {
		t.Fatal("config wrote a block for a device whose slot.json is gone")
	}
	if _, err := os.Stat(cfg); err == nil {
		t.Fatal("an ssh config was created")
	}
}

// --- slot.json: missing, damaged and another binding's are three different things --------------

func TestTrustAndConfigNeverRewriteADamagedOrForeignSlotJSON(t *testing.T) {
	for name, body := range map[string]string{
		"damaged": "{broken",
		"foreign": `{"origin":"https://elsewhere.example.com","membership":"mem_other","slug":"team-x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f, a := tenantServer(t, "team-a", "team-b")
			loginAs(t, a, f, "")
			loginAs(t, a, f, "team-b")
			b := setOf(a, f.origin).bySlug("team-b")
			if err := os.WriteFile(b.slot.metaPath(), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			rec := readFile(t, b.slot.recordPath())
			kh := readFile(t, a.store.knownHostsPath())
			if rc := a.runArgs("trust", f.origin, "--tenant", "team-b"); rc == 0 {
				t.Fatal("trust must refuse")
			}
			a.out().Reset()
			if rc := a.runArgs("config", f.origin, "--tenant", "team-b"); rc == 0 {
				t.Fatalf("config must not offer a device whose slot.json is not its own:\n%s", a.out())
			}
			if got := readFile(t, b.slot.metaPath()); got != body {
				t.Fatalf("slot.json was rewritten: %s", got)
			}
			if readFile(t, b.slot.recordPath()) != rec || readFile(t, a.store.knownHostsPath()) != kh {
				t.Fatal("the record or known_hosts changed")
			}
		})
	}
}

func TestTrustDoesNotWriteSlotJSONOverOneThatAppearedWhileItWaited(t *testing.T) {
	f, a := tenantServer(t, "team-a", "team-b")
	loginAs(t, a, f, "")
	loginAs(t, a, f, "team-b")
	b := setOf(a, f.origin).bySlug("team-b")
	if err := os.Remove(b.slot.metaPath()); err != nil {
		t.Fatal(err)
	}
	foreign := `{"origin":"` + f.origin + `","membership":"mem_other","slug":"team-x"}`
	a.afterFetch = func() {
		a.afterFetch = nil
		if err := os.WriteFile(b.slot.metaPath(), []byte(foreign), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if rc := a.runArgs("trust", f.origin, "--tenant", "team-b"); rc == 0 {
		t.Fatal("trust must refuse")
	}
	if got := readFile(t, b.slot.metaPath()); got != foreign {
		t.Fatalf("slot.json was overwritten: %s", got)
	}
}

// --- a held answer still names the tenant -----------------------------------------------------

func TestTrustLabelsAnOldDeviceFromAHeldAnswerAndPinsNothing(t *testing.T) {
	f, a, d := oldStore(t)
	upgradeServer(f, d)
	f.mu.Lock()
	f.hostSt = "held"
	f.mu.Unlock()
	pinBefore, _, _ := a.store.pinned(d.Alias)
	if rc := a.runArgs("trust", f.origin); rc == 0 {
		t.Fatal("a held key must not be pinned")
	}
	p := setOf(a, f.origin).primary()
	if p.rec.Membership == "" || p.rec.Tenant != "team-a" {
		t.Fatalf("the held answer's label was dropped: %+v", p.rec)
	}
	if got, _, _ := a.store.pinned(d.Alias); got != pinBefore {
		t.Fatal("the pin changed on a held answer")
	}
}

func TestTrustRecordsATenantRenameFromAHeldAnswer(t *testing.T) {
	f, a := tenantServer(t, "team-a")
	loginAs(t, a, f, "")
	p := setOf(a, f.origin).primary()
	f.mu.Lock()
	f.hostSt = "held"
	f.mu.Unlock()
	setHostLabel(f, p.rec.Membership, "team-renamed")
	if rc := a.runArgs("trust", f.origin); rc == 0 {
		t.Fatal("held")
	}
	q := setOf(a, f.origin).primary()
	if q.rec.Tenant != "team-renamed" || q.rec.Slot != "team-a" || q.rec.Alias != p.rec.Alias {
		t.Fatalf("after the rename: %+v", q.rec)
	}
}

// --- an older server's answer never takes a name that has an owner ----------------------------

func TestAnUnlabelledAnswerDoesNotTakeAnAliasThatHasAnOwner(t *testing.T) {
	f, a := tenantServer(t, "team-a")
	loginAs(t, a, f, "")
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	// What `uninstall --keep-known-hosts` leaves: the owner line stays, the claim is gone.
	if err := os.Remove(a.store.claimPath(f.origin)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.labelled = false // an older server now
	f.mu.Unlock()
	revoked := revokedCount(f)
	if rc := a.runArgs("login", f.origin); rc == 0 || revokedCount(f) != revoked+1 {
		t.Fatalf("rc=%d revoked %d->%d stderr=%s", rc, revoked, revokedCount(f), a.errs())
	}
	if len(setOf(a, f.origin).devices()) != 0 {
		t.Fatal("an unlabelled device was stored under an alias with an owner")
	}
}

// --- the same fingerprint in two slots is never removed on a guess -------------------------------

func TestLogoutRefusesWhateverIsChosenWhenTheFingerprintIsInTwoSlots(t *testing.T) {
	f, a, _, pb := twoTenants(t)
	orphan := a.store.tenantSlot(f.origin, "team-c", "mem_c")
	if err := a.store.ensureSlotDir(orphan); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan.keyPath(), []byte(readFile(t, pb.slot.keyPath())), 0o600); err != nil {
		t.Fatal(err)
	}
	fp := pb.rec.Fingerprint
	if rc := a.runArgs("logout", f.origin, "--tenant", "team-b"); rc == 0 || revokedCount(f) != 0 {
		t.Fatalf("logout by tenant: rc=%d revoked=%d", rc, revokedCount(f))
	}
	for _, in := range []string{"1\n", "2\n"} {
		a.interactive = true
		a.stdin = strings.NewReader(in)
		if rc := a.runArgs("logout", f.origin, "--fingerprint", fp); rc == 0 || revokedCount(f) != 0 {
			t.Fatalf("logout by fingerprint, answer %q: rc=%d revoked=%d", in, rc, revokedCount(f))
		}
	}
	if _, err := os.Stat(pb.slot.keyPath()); err != nil {
		t.Fatal("a key was removed")
	}
	if _, err := os.Stat(orphan.keyPath()); err != nil {
		t.Fatal("the other key was removed")
	}
}

// --- round 3 ---------------------------------------------------------------------------------

func TestATenantRenameIsNotRecordedOverADamagedOrForeignSlotJSON(t *testing.T) {
	for _, state := range []string{"trusted", "held", "never"} {
		for name, body := range map[string]string{
			"damaged": "{broken",
			"foreign": `{"origin":"https://elsewhere.example.com","membership":"mem_other","slug":"team-x"}`,
		} {
			t.Run(state+"/"+name, func(t *testing.T) {
				f, a, _, pb := twoTenants(t)
				if err := os.WriteFile(pb.slot.metaPath(), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				f.mu.Lock()
				f.hostSt = state
				f.mu.Unlock()
				setHostLabel(f, pb.rec.Membership, "team-b-renamed")
				rec := readFile(t, pb.slot.recordPath())
				kh := readFile(t, a.store.knownHostsPath())
				if rc := a.runArgs("trust", f.origin, "--tenant", "team-b"); rc == 0 {
					t.Fatal("trust must refuse")
				}
				if readFile(t, pb.slot.recordPath()) != rec {
					t.Fatal("the record was rewritten")
				}
				if got := readFile(t, pb.slot.metaPath()); got != body {
					t.Fatalf("slot.json was rewritten: %s", got)
				}
				if readFile(t, a.store.knownHostsPath()) != kh {
					t.Fatal("known_hosts changed")
				}
			})
		}
	}
}

func TestUninstallReplacesTheEpochEvenWhenThereIsNoStoreYet(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	if _, err := os.Lstat(a.store.root); err == nil {
		t.Fatal("the test needs a machine without a store")
	}
	replaced := 0
	defer func(old func(string, string) error) { epochReplace = old }(epochReplace)
	real := epochReplace
	epochReplace = func(from, to string) error { replaced++; return real(from, to) }
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("uninstall rc=%d stderr=%s", rc, a.errs())
	}
	if replaced != 1 {
		t.Fatalf("the epoch was written %d times; a login that starts at once must find a new one", replaced)
	}
}

func TestLogoutComparesTheKeyFileWhenARecordKeepsAStaleFingerprint(t *testing.T) {
	f, a, _, pb := twoTenants(t)
	orphan := a.store.tenantSlot(f.origin, "team-c", "mem_c")
	if err := a.store.ensureSlotDir(orphan); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan.keyPath(), []byte(readFile(t, pb.slot.keyPath())), 0o600); err != nil {
		t.Fatal(err)
	}
	real := pb.rec.Fingerprint
	stale := pb.rec
	stale.Fingerprint = "SHA256:stale"
	if err := a.store.writeRecord(pb.slot, stale); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"logout", f.origin, "--tenant", "team-b", "--local"},
		{"logout", f.origin, "--tenant", "team-b"},
	} {
		if rc := a.runArgs(args...); rc == 0 || revokedCount(f) != 0 {
			t.Fatalf("%v: rc=%d revoked=%d", args, rc, revokedCount(f))
		}
	}
	// Chosen from the list by the key file's fingerprint, the other copy is still seen.
	a.interactive = true
	a.stdin = strings.NewReader("1\n")
	a.out().Reset()
	if rc := a.runArgs("logout", f.origin, "--fingerprint", real, "--local"); rc == 0 {
		t.Fatalf("rc=%d", rc)
	}
	if shown := a.out().String(); !strings.Contains(shown, real) || strings.Contains(shown, "SHA256:stale") {
		t.Fatalf("the list must show the key file's fingerprint, not the record's:\n%s", shown)
	}
	for _, p := range []string{pb.slot.keyPath(), orphan.keyPath()} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s was removed", p)
		}
	}
}

func TestATenantRenameIsNotRecordedWhenTheNameHasAnotherOwner(t *testing.T) {
	f, a, _, pb := twoTenants(t)
	kh := readFile(t, a.store.knownHostsPath())
	line := "# af-ssh-helper owner " + pb.rec.Alias + " " + f.origin + " " + pb.rec.Membership
	if !strings.Contains(kh, line) {
		t.Fatalf("no owner line for the second tenant in:\n%s", kh)
	}
	kh = strings.Replace(kh, line, line[:len(line)-len(pb.rec.Membership)]+"mem_other", 1)
	if err := os.WriteFile(a.store.knownHostsPath(), []byte(kh), 0o600); err != nil {
		t.Fatal(err)
	}
	setHostLabel(f, pb.rec.Membership, "team-b-renamed")
	rec := readFile(t, pb.slot.recordPath())
	if rc := a.runArgs("trust", f.origin, "--tenant", "team-b"); rc == 0 {
		t.Fatal("trust must refuse")
	}
	if readFile(t, pb.slot.recordPath()) != rec {
		t.Fatal("the record was rewritten under another tenant's name")
	}
}

func TestSlotMetaIsReadOnceWhenItIsJudged(t *testing.T) {
	_, a, _, pb := twoTenants(t)
	before := readFile(t, pb.slot.metaPath())
	reads := 0
	slotMetaRead = func(path string) {
		reads++
		if reads == 1 {
			// What a second read would see: the file no longer private, so unreadable to the helper.
			_ = os.Chmod(path, 0o644)
		}
	}
	defer func() { slotMetaRead = nil }()
	err := a.ensureSlotMetaLocked(pb.slot, pb.rec)
	slotMetaRead = nil
	_ = os.Chmod(pb.slot.metaPath(), 0o600)
	if err != nil || reads != 1 || readFile(t, pb.slot.metaPath()) != before {
		t.Fatalf("err=%v reads=%d: the verdict must rest on one read, and an existing slot.json is never rewritten", err, reads)
	}
}

func TestARenameStopsWhenTheOwnerLinesCannotBeRead(t *testing.T) {
	f, a, _, pb := twoTenants(t)
	kh := readFile(t, a.store.knownHostsPath())
	line := "# af-ssh-helper owner " + pb.rec.Alias + " " + f.origin + " " + pb.rec.Membership
	if err := os.WriteFile(a.store.knownHostsPath(), []byte(kh+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := readFile(t, pb.slot.recordPath())
	if err := a.renameTenantLocked(pb.rec, "team-b-renamed"); err == nil {
		t.Fatal("a rename was recorded while known_hosts has two owner lines for the name")
	}
	if readFile(t, pb.slot.recordPath()) != rec {
		t.Fatal("the record was rewritten")
	}
}
