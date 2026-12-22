package main

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
)

// The store epoch makes a login that was waiting in a browser fail closed across an `uninstall`
// (ADR 0152 addendum 2026-12-22, "The store epoch").

func TestLoginSecuresTheEpochBeforeTheBrowserOpens(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	seen := ""
	a.openBrowser = func(page string) error {
		b, err := os.ReadFile(a.store.epochPath())
		if err != nil {
			t.Errorf("no epoch when the browser opened: %v", err)
		}
		seen = strings.TrimSpace(string(b))
		return browserApproves(t, f, page, nil)
	}
	if rc := a.runArgs("login", f.origin); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	if !epochRE.MatchString(seen) {
		t.Fatalf("epoch %q is not a random 128-bit token", seen)
	}
}

// waitingLogin starts a login that blocks in the browser until release is closed, and returns what
// it ended with.
func waitingLogin(t *testing.T, a *app, f *fakeServer, during func()) (rc int, exchanges int) {
	t.Helper()
	release := make(chan struct{})
	opened := make(chan struct{})
	a.openBrowser = func(page string) error { close(opened); <-release; return browserApproves(t, f, page, nil) }
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); rc = a.runArgs("login", f.origin) }()
	<-opened
	during()
	close(release)
	wg.Wait()
	return rc, len(f.requests("/ssh/login/exchange"))
}

func TestUninstallWhileALoginWaitsFailsTheLoginClosed(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	other, _, _ := testApp(t, f)
	other.store = a.store
	rc, exchanges := waitingLogin(t, a, f, func() {
		if urc := other.runArgs("uninstall"); urc != 0 {
			t.Errorf("uninstall rc=%d", urc)
		}
	})
	if rc == 0 || exchanges != 0 || !strings.Contains(errOut.String(), "reset") {
		t.Fatalf("rc=%d exchanges=%d stderr=%s", rc, exchanges, errOut)
	}
	if left := filesNamed(t, a.store.root, "key"); len(left) != 0 {
		t.Fatalf("a key was written after the uninstall: %v", left)
	}
	if _, err := os.Stat(a.store.knownHostsPath()); err == nil {
		t.Fatal("known_hosts was recreated after the uninstall")
	}
}

func TestLoginFailsClosedWhenTheEpochIsMissingOrMalformedWhenTheBrowserReturns(t *testing.T) {
	for name, damage := range map[string]func(a *app){
		"deleted":   func(a *app) { _ = os.Remove(a.store.epochPath()) },
		"malformed": func(a *app) { _ = os.WriteFile(a.store.epochPath(), []byte("not a token\n"), 0o600) },
		"changed":   func(a *app) { _ = writeSecret(a.store.epochPath(), []byte("00000000000000000000000000000000\n")) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, false)
			a, _, _ := testApp(t, f)
			rc, exchanges := waitingLogin(t, a, f, func() { damage(a) })
			if rc == 0 || exchanges != 0 {
				t.Fatalf("rc=%d exchanges=%d: a missing, malformed or changed epoch must stop the login before the exchange", rc, exchanges)
			}
		})
	}
}

func TestLoginRefusesAMalformedEpochAtTheStart(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	if err := a.store.ensureDirs(""); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(a.store.epochPath(), []byte("junk\n"), 0o600)
	opened := 0
	a.openBrowser = func(string) error { opened++; return nil }
	if rc := a.runArgs("login", f.origin); rc == 0 || opened != 0 {
		t.Fatalf("rc=%d opened=%d", rc, opened)
	}
	if got := readFile(t, a.store.epochPath()); got != "junk\n" {
		t.Fatalf("a malformed epoch was replaced by login: %q", got)
	}
}

func TestUninstallReplacesTheEpochBeforeItRemovesAnything(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	before := readFile(t, a.store.epochPath())
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	after := readFile(t, a.store.epochPath())
	if after == before || !epochRE.MatchString(strings.TrimSpace(after)) {
		t.Fatalf("the epoch was not replaced: %q -> %q", before, after)
	}
}

func TestUninstallRemovesNothingWhenTheEpochCannotBeReplaced(t *testing.T) {
	for name, fail := range map[string]func(t *testing.T){
		"folder flush": func(t *testing.T) {
			old := epochFlush
			epochFlush = func(string) error { return errors.New("flush failed") }
			t.Cleanup(func() { epochFlush = old })
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, false)
			a, _, _ := testApp(t, f)
			d := loginOK(t, a, f)
			before := snapshot(t, a.store.root)
			fail(t)
			if rc := a.runArgs("uninstall"); rc == 0 {
				t.Fatal("uninstall must fail")
			}
			if f.isRevoked(d.DeviceID) {
				t.Fatal("a device was revoked although nothing could be removed")
			}
			// Everything that was there is still there, and unchanged apart from a replaced token.
			after := snapshot(t, a.store.root)
			for p, v := range before {
				if strings.HasSuffix(p, "/epoch") {
					continue
				}
				if after[p] != v {
					t.Errorf("%s changed or vanished", p)
				}
			}
		})
	}
}

func TestUninstallRemovesNothingWhenTheEpochFileCannotBeWritten(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	// A directory where the token file is: the replacement cannot be made.
	if err := os.Remove(a.store.epochPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.store.epochPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if rc := a.runArgs("uninstall"); rc == 0 || f.isRevoked(d.DeviceID) {
		t.Fatalf("rc=%d revoked=%v", rc, f.isRevoked(d.DeviceID))
	}
	if _, err := a.store.loadDevice(f.origin); err != nil {
		t.Fatalf("the device was removed: %v", err)
	}
}

func TestTrustAndConfigCreateTheEpochOfAStoreMadeByAnOlderHelper(t *testing.T) {
	for _, cmd := range []string{"trust", "config"} {
		t.Run(cmd, func(t *testing.T) {
			f := newFake(t, false)
			a, _, _ := testApp(t, f)
			loginOK(t, a, f)
			if err := os.Remove(a.store.epochPath()); err != nil {
				t.Fatal(err)
			}
			if rc := a.runArgs(cmd, f.origin); rc != 0 {
				t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
			}
			if _, err := a.store.readEpoch(); err != nil {
				t.Fatalf("no epoch afterwards: %v", err)
			}
		})
	}
}

func TestTrustWritesNothingWhenTheEpochIsGoneAtTheWrite(t *testing.T) {
	f := newFake(t, false)
	f.hostSt = "never"
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	f.mu.Lock()
	f.hostSt = "trusted"
	f.mu.Unlock()
	// The epoch is deleted between the question and the write: a missing token is a failure, and
	// is not created again.
	a.afterFetch = func() { _ = os.Remove(a.store.epochPath()) }
	if rc := a.runArgs("trust", f.origin); rc == 0 {
		t.Fatal("trust must fail")
	}
	if _, has, _ := a.store.pinned(d.Alias); has {
		t.Fatal("a pin was written")
	}
	if _, err := os.Stat(a.store.epochPath()); err == nil {
		t.Fatal("the missing epoch was created again")
	}
}

func TestFirstPinIsWrittenOnlyWhenEpochRecordAndOwnerAreUnchanged(t *testing.T) {
	for name, change := range map[string]func(a *app, origin string){
		"epoch": func(a *app, _ string) {
			_ = writeSecret(a.store.epochPath(), []byte("11111111111111111111111111111111\n"))
		},
		"record": func(a *app, o string) { _ = os.Remove(a.store.primarySlot(o).recordPath()) },
		"owner": func(a *app, o string) {
			_ = a.store.pin("af-ssh-other", "ssh-ed25519 AAAA", nil) // anything: make known_hosts change nothing of ours
			rel, _ := a.store.lockKnownHosts(0)
			defer rel()
			lines, _, _, _ := a.store.pinnedLines("")
			_ = a.store.writeKnownLocked(dropOwner(lines, hostAlias(o)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, false).withTenants("team-a")
			a, _, _ := testApp(t, f)
			a.afterFetch = func() { change(a, f.origin) }
			rc := a.runArgs("login", f.origin)
			if rc != 0 {
				t.Fatalf("login itself still ends 0: rc=%d stderr=%s", rc, a.stderr)
			}
			if _, has, _ := a.store.pinned(hostAlias(f.origin)); has {
				t.Fatal("a pin was written although the store changed under it")
			}
			if !strings.Contains(a.out().String(), "Next:") {
				t.Fatalf("no next step:\n%s", a.out())
			}
		})
	}
}
