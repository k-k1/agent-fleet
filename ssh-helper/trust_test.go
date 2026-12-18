package main

import (
	"os"
	"strings"
	"testing"
)

// signedInUnpinned signs in against a Workspace that has not started, so nothing is pinned.
func signedInUnpinned(t *testing.T) (*fakeServer, *app, device) {
	t.Helper()
	f := newFake(t, false)
	f.hostSt = "never"
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	f.mu.Lock()
	f.hostSt = "trusted"
	f.mu.Unlock()
	a.out().Reset()
	return f, a, d
}

func TestTrustPinsWhenNothingIsPinned(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	if rc := a.runArgs("trust", f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	got, has, _ := a.store.pinned(d.Alias)
	if !has || got != f.hostKey {
		t.Fatalf("pinned %q (%v)", got, has)
	}
	if !strings.Contains(a.out().String(), fingerprintOfLine(f.hostKey)) {
		t.Errorf("the fingerprint is not shown:\n%s", a.out())
	}
	// The known_hosts line is exactly what OpenSSH reads: alias, type, key.
	if line := strings.TrimSpace(readFile(t, a.store.knownHostsPath())); line != d.Alias+" "+f.hostKey {
		t.Fatalf("known_hosts = %q", line)
	}
	// Run again: nothing to do.
	a.out().Reset()
	if rc := a.runArgs("trust"); rc != 0 || !strings.Contains(a.out().String(), "Nothing to do") {
		t.Fatalf("rc=%d out=%s", rc, a.out())
	}
}

func TestTrustNeverChangesAPinWithoutReplace(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	if rc := a.runArgs("trust", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	old := f.hostKey
	f.mu.Lock()
	f.hostKey = testHostKey(t)
	f.mu.Unlock()
	a.out().Reset()
	if rc := a.runArgs("trust", f.origin); rc != exitRefused {
		t.Fatalf("rc=%d", rc)
	}
	if got, _, _ := a.store.pinned(d.Alias); got != old {
		t.Fatalf("the pin was changed without --replace: %q", got)
	}
	// Both fingerprints are shown, so the member can compare before typing --replace.
	for _, fp := range []string{fingerprintOfLine(old), fingerprintOfLine(f.hostKey)} {
		if !strings.Contains(a.out().String(), fp) {
			t.Errorf("fingerprint %s missing from:\n%s", fp, a.out())
		}
	}
	if !strings.Contains(a.errText(), "--replace") {
		t.Errorf("no hint about --replace")
	}

	a.out().Reset()
	if rc := a.runArgs("trust", f.origin, "--replace", fingerprintOfLine(f.hostKey)); rc != 0 {
		t.Fatalf("--replace rc=%d stderr=%s", rc, a.stderr)
	}
	if got, _, _ := a.store.pinned(d.Alias); got != f.hostKey {
		t.Fatalf("--replace did not pin the new key: %q", got)
	}
	if !strings.Contains(a.out().String(), fingerprintOfLine(old)) || !strings.Contains(a.out().String(), fingerprintOfLine(f.hostKey)) {
		t.Errorf("--replace did not show both fingerprints:\n%s", a.out())
	}
	if n := strings.Count(readFile(t, a.store.knownHostsPath()), d.Alias); n != 1 {
		t.Fatalf("known_hosts has %d lines for the alias", n)
	}
}

func TestTrustHeldRefusesAndSaysWhoApproves(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	f.mu.Lock()
	f.hostSt = "held"
	f.mu.Unlock()
	if rc := a.runArgs("trust", f.origin, "--replace", "SHA256:x"); rc != exitRefused {
		t.Fatalf("rc=%d", rc)
	}
	if !strings.Contains(a.errText(), "approved in the Console") {
		t.Errorf("stderr = %q", a.stderr)
	}
	if _, has, _ := a.store.pinned(d.Alias); has {
		t.Fatal("a held key was pinned")
	}
}

func TestTrustBeforeTheWorkspaceEverStarted(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	f.mu.Lock()
	f.hostSt = "never"
	f.mu.Unlock()
	if rc := a.runArgs("trust", f.origin); rc != exitRefused || !strings.Contains(a.errText(), "start it once") {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if _, has, _ := a.store.pinned(d.Alias); has {
		t.Fatal("pinned something")
	}
}

func TestTrustRefusesAHostKeyThatCouldInjectALine(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	for _, bad := range []string{
		f.hostKey + "\n* ssh-ed25519 AAAA",
		"ssh-ed25519 !!!notbase64",
		"ssh-rsa " + strings.Fields(f.hostKey)[1], // type does not match the blob
		"ssh-ed25519",
		"",
	} {
		f.mu.Lock()
		f.hostKey = bad
		f.mu.Unlock()
		if rc := a.runArgs("trust", f.origin); rc == 0 {
			t.Errorf("%q was accepted", bad)
		}
		if _, has, _ := a.store.pinned(d.Alias); has {
			t.Fatalf("%q was pinned", bad)
		}
	}
}

func TestTrustRefusesAnUnknownOrRevokedDevice(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	f.mu.Lock()
	delete(f.devices, d.DeviceID)
	f.mu.Unlock()
	if rc := a.runArgs("trust", f.origin); rc != exitRefused || !strings.Contains(a.errText(), "does not accept this device") {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
}

func TestPinStoreOnlyAddsWhenEmpty(t *testing.T) {
	s := &store{root: t.TempDir()}
	os.Chmod(s.root, 0o700)
	k1, k2 := testHostKey(t), testHostKey(t)
	if err := s.pin("alias", k1, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.pin("alias", k2, nil); err != errAlreadyPinned {
		t.Fatalf("a second pin without replace: %v", err)
	}
	if got, _, _ := s.pinned("alias"); got != k1 {
		t.Fatalf("pin changed to %q", got)
	}
	// Another alias in the same file is untouched by a replace.
	if err := s.pin("other", k1, nil); err != nil {
		t.Fatal(err)
	}
	// A replace is bound to the key the member was shown.
	if err := s.pin("alias", k2, &k2); err != errPinChanged {
		t.Fatalf("replace of a key that is not the pinned one: %v", err)
	}
	if err := s.pin("alias", k2, &k1); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.pinned("other"); got != k1 {
		t.Fatal("replacing one alias changed another")
	}
}

func TestDecidePin(t *testing.T) {
	for _, tc := range []struct {
		existing string
		has      bool
		offered  string
		replace  bool
		want     pinAction
	}{
		{"", false, "k", false, pinNew},
		{"", false, "k", true, pinNew},
		{"k", true, "k", false, pinSame},
		{"a", true, "b", false, pinConflict},
		{"a", true, "b", true, pinReplace},
	} {
		if got := decidePin(tc.existing, tc.has, tc.offered, tc.replace); got != tc.want {
			t.Errorf("%+v: %v", tc, got)
		}
	}
}
