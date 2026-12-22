package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (a *app) errText() string { return a.stderr.(interface{ String() string }).String() }

func TestLogoutRevokesOnTheServerThenDeletesTheKey(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	a.out().Reset()
	if rc := a.runArgs("logout"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if !f.isRevoked(d.DeviceID) {
		t.Fatal("the server did not revoke the device")
	}
	if fileExists(filepath.Join(a.store.originDir(f.origin), "key")) || fileExists(filepath.Join(a.store.originDir(f.origin), "device.json")) {
		t.Fatal("the key is still on disk")
	}
	if _, has, _ := a.store.pinned(d.Alias); !has {
		t.Error("logout removed the pinned host key; only uninstall does")
	}
	if !strings.Contains(a.out().String(), "revoked") {
		t.Errorf("stdout = %q", a.out())
	}
}

// The key is deleted only after the server confirmed: otherwise a failed logout would leave a
// valid device whose key is gone, and nobody could revoke it from this machine.
func TestLogoutOfflineKeepsTheKeyAndSaysSo(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	f.srv.Close()
	a.out().Reset()
	if rc := a.runArgs("logout", f.origin); rc == 0 {
		t.Fatal("logout reported success without the server")
	}
	out := a.out().String()
	for _, want := range []string{"NOT confirmed revoked", "stays valid until it is revoked in the Console", "logout " + f.origin + " --local"} {
		if !strings.Contains(oneLine(out), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(strings.ToLower(out), "signed out") {
		t.Error("claims a sign-out it could not confirm")
	}
	if _, err := a.store.loadKey(d); err != nil {
		t.Fatalf("the key was deleted without a confirmation: %v", err)
	}
}

func TestLogoutDoesNotTrustAnAnswerThatIsNotRevoked(t *testing.T) {
	for _, status := range []int{401, 404, 500, 503} {
		f := newFake(t, false)
		a, _, _ := testApp(t, f)
		d := loginOK(t, a, f)
		f.mu.Lock()
		f.logoutSt = status
		f.mu.Unlock()
		if rc := a.runArgs("logout", f.origin); rc == 0 {
			t.Errorf("status %d: logout succeeded", status)
		}
		if _, err := a.store.loadKey(d); err != nil {
			t.Errorf("status %d: the key was deleted: %v", status, err)
		}
		if f.isRevoked(d.DeviceID) {
			t.Errorf("status %d: revoked", status)
		}
	}
}

func TestLogoutLocalDeletesWithoutAskingTheServer(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	n := len(f.requests(""))
	if rc := a.runArgs("logout", "--local", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	if len(f.requests("")) != n || f.isRevoked(d.DeviceID) {
		t.Fatal("--local contacted the server")
	}
	if fileExists(filepath.Join(a.store.originDir(f.origin), "key")) || fileExists(filepath.Join(a.store.originDir(f.origin), "device.json")) {
		t.Fatal("the key is still on disk")
	}
	if !strings.Contains(oneLine(a.out().String()), "stays valid until it is revoked in the Console") {
		t.Errorf("stdout = %q", a.out())
	}
}

func TestLogoutWhenNotSignedIn(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	if rc := a.runArgs("logout", f.origin); rc != exitNotReady {
		t.Fatalf("rc=%d", rc)
	}
}

func TestUninstallRevokesAndRemovesEverything(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	if rc := a.runArgs("config", f.origin, "--write", "--yes"); rc != 0 {
		t.Fatal(rc)
	}
	cfg, _ := a.sshConfigPath()
	if !strings.Contains(readFile(t, cfg), "af-ssh-helper") {
		t.Fatal("config block not written")
	}
	a.out().Reset()
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if !f.isRevoked(d.DeviceID) {
		t.Fatal("the device was not revoked")
	}
	if left := filesUnder(t, a.store.root); len(left) != 0 {
		t.Fatalf("files left under the helper's directory: %v", left)
	}
	if strings.Contains(readFile(t, cfg), "af-ssh-helper") {
		t.Fatal("the ssh config block is still there")
	}
	if _, err := os.Stat(a.exe); !os.IsNotExist(err) {
		t.Fatal("the binary was not deleted on Unix")
	}
}

func TestUninstallAfterLogoutDoesNotWarnAboutRevocation(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	if rc := a.runArgs("logout", f.origin); rc != 0 || !f.isRevoked(d.DeviceID) {
		t.Fatalf("logout did not revoke the device: rc=%d stderr=%s", rc, a.stderr)
	}
	a.out().Reset()
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if out := a.out().String(); strings.Contains(out, "NOT confirmed revoked") {
		t.Errorf("uninstall warned about an already revoked device:\n%s", out)
	}
}

func TestUninstallWarnsWhenOnlyTheDeviceKeyRemains(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	dir := a.store.originDir(f.origin)
	if err := os.Remove(filepath.Join(dir, "device.json")); err != nil {
		t.Fatal(err)
	}
	a.out().Reset()
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if out := a.out().String(); !strings.Contains(oneLine(out), oneLine(unconfirmedHint+" Revoke it in the Console: "+filepath.Base(dir))) {
		t.Errorf("uninstall did not warn about the remaining key:\n%s", out)
	}
	if f.isRevoked(d.DeviceID) || fileExists(filepath.Join(dir, "key")) {
		t.Error("uninstall should remove the local key without revoking an unidentifiable device")
	}
}

func TestUninstallWarnsWhenDeviceRecordCannotIdentifyOrigin(t *testing.T) {
	for _, tc := range []struct{ name, record string }{
		{"no origin", `{}`},
		{"invalid JSON", `{`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, false)
			a, _, _ := testApp(t, f)
			loginOK(t, a, f)
			dir := a.store.originDir(f.origin)
			if err := writeSecret(filepath.Join(dir, "device.json"), []byte(tc.record)); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "key")); err != nil {
				t.Fatal(err)
			}
			a.out().Reset()
			if rc := a.runArgs("uninstall"); rc != 0 {
				t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
			}
			if out := a.out().String(); !strings.Contains(oneLine(out), oneLine(unconfirmedHint+" Revoke it in the Console: "+filepath.Base(dir))) {
				t.Errorf("uninstall did not report the unidentifiable device:\n%s", out)
			}
		})
	}
}

func TestUninstallKeepsKnownHostsOnRequest(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	if rc := a.runArgs("uninstall", "--keep-known-hosts"); rc != 0 {
		t.Fatal(rc)
	}
	if _, err := os.Stat(a.store.knownHostsPath()); err != nil {
		t.Fatal("known_hosts was removed although --keep-known-hosts was given")
	}
	for _, n := range filesUnder(t, a.store.root) {
		if filepath.Base(n) == "key" || filepath.Base(n) == "device.json" {
			t.Fatal("the keys were kept")
		}
	}
}

func TestUninstallOfflineSaysThePlainTruthAndStillRemoves(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	f.srv.Close()
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	out := a.out().String()
	if !strings.Contains(out, "NOT confirmed revoked") || !strings.Contains(out, "Console") {
		t.Errorf("stdout:\n%s", out)
	}
	if left := filesUnder(t, a.store.root); len(left) != 0 {
		t.Fatalf("not removed: %v", left)
	}
}

func TestUninstallOnWindowsPrintsTheBinaryPathAndKeepsIt(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	a.goos = "windows"
	loginOK(t, a, f)
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatal(rc)
	}
	if _, err := os.Stat(a.exe); err != nil {
		t.Fatal("the running binary was deleted on Windows")
	}
	if !strings.Contains(a.out().String(), a.exe) {
		t.Errorf("the path to delete is not printed:\n%s", a.out())
	}
}

// A 200 that does not say {"revoked":true} is not a confirmation.
func TestLogoutNeedsTheServerToSayRevoked(t *testing.T) {
	for _, body := range []string{`{"revoked":false}`, `{}`, `ok`, `[]`} {
		f := newFake(t, false)
		a, _, _ := testApp(t, f)
		d := loginOK(t, a, f)
		f.mu.Lock()
		f.logoutBody = body
		f.mu.Unlock()
		if rc := a.runArgs("logout", f.origin); rc == 0 {
			t.Errorf("%s: logout succeeded", body)
		}
		if _, err := a.store.loadKey(d); err != nil {
			t.Errorf("%s: the key was deleted: %v", body, err)
		}
	}
}

// filesUnder lists what the helper leaves behind, lock files excluded: they stay on purpose,
// because deleting a held lock file would let the next process lock a different file.
func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		// The epoch file is never removed, like the lock files: it holds no secret and `uninstall`
		// only replaces its token.
		if err == nil && !fi.IsDir() && !strings.HasSuffix(p, ".lock") && filepath.Base(p) != "epoch" {
			out = append(out, p)
		}
		return nil
	})
	return out
}
