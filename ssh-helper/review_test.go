package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// effectiveSSH returns what OpenSSH itself would use for a host, from `ssh -G`.
func effectiveSSH(t *testing.T, cfg, host string) map[string][]string {
	t.Helper()
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh binary")
	}
	out, err := exec.Command(ssh, "-G", "-F", cfg, host).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh -G: %v\n%s", err, out)
	}
	m := map[string][]string{}
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(l, " ")
		m[k] = append(m[k], v)
	}
	return m
}

// The block has to win in OpenSSH itself: a "Host *" written earlier by the user (the usual
// StrictHostKeyChecking no, a shared known_hosts) must not decide this host's trust.
func TestTheBlockWinsOverAnEarlierHostStarInRealSSH(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	cfg, _ := a.sshConfigPath()
	os.MkdirAll(filepath.Dir(cfg), 0o700)
	hostile := "Include /nonexistent/*\nHost *\n  StrictHostKeyChecking no\n  UserKnownHostsFile /dev/null\n  GlobalKnownHostsFile /etc/ssh/ssh_known_hosts\n  IdentityFile ~/.ssh/id_other\n  ProxyCommand nc %h %p\n  UpdateHostKeys yes\n  VerifyHostKeyDNS yes\n  User someone\n"
	os.WriteFile(cfg, []byte(hostile), 0o600)
	if rc := a.runArgs("config", f.origin, "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d %s", rc, a.stderr)
	}
	got := effectiveSSH(t, cfg, "af-workspace")
	key := filepath.Join(a.store.originDir(f.origin), "key")
	want := map[string]string{
		"stricthostkeychecking": "true",
		"userknownhostsfile":    a.store.knownHostsPath(),
		"globalknownhostsfile":  a.store.knownHostsPath(),
		"identityfile":          key,
		"identitiesonly":        "yes",
		"hostkeyalias":          d.Alias,
		"user":                  "dev",
		"updatehostkeys":        "false",
		"verifyhostkeydns":      "false",
	}
	for k, v := range want {
		if len(got[k]) == 0 || got[k][0] != v {
			t.Errorf("%s = %v, want %q first", k, got[k], v)
		}
	}
	if pc := got["proxycommand"]; len(pc) == 0 || !strings.Contains(pc[0], "connect") {
		t.Errorf("proxycommand = %v", pc)
	}
}

// The key file the block names is in a form OpenSSH reads.
func TestSSHKeygenReadsTheStoredKey(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("no ssh-keygen")
	}
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	out, err := exec.Command(keygen, "-y", "-f", filepath.Join(a.store.originDir(f.origin), "key")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	priv, _ := a.store.loadKey(d)
	if got := strings.TrimSpace(string(out)); got != sshPublicLine(priv.Public().(ed25519.PublicKey)) {
		t.Fatalf("ssh-keygen -y = %q", got)
	}
}

func TestConfigNeverTouchesMismatchedOrDamagedMarkers(t *testing.T) {
	block := "# >>> af-ssh-helper x >>>\nHost x\n# <<< af-ssh-helper x <<<\n"
	for name, body := range map[string]string{
		"begin x end y":      "# >>> af-ssh-helper x >>>\nuser stuff\n# <<< af-ssh-helper y <<<\n",
		"end without begin":  "Host a\n# <<< af-ssh-helper x <<<\nHost b\n",
		"begin begin end":    "# >>> af-ssh-helper x >>>\nHost keep\n# >>> af-ssh-helper y >>>\n# <<< af-ssh-helper y <<<\n",
		"begin never closed": "Host a\n# >>> af-ssh-helper y >>>\nHost keep-me\n",
	} {
		if _, _, err := applySSHBlock(body, "x", block); err == nil {
			t.Errorf("%s: apply edited a damaged file", name)
		}
		p := filepath.Join(t.TempDir(), "config")
		os.WriteFile(p, []byte(body), 0o600)
		if n, err := removeSSHBlocks(p); err == nil || n != 0 {
			t.Errorf("%s: remove n=%d err=%v", name, n, err)
		}
		if readFile(t, p) != body {
			t.Errorf("%s: the user's lines were changed", name)
		}
	}
}

func TestConfigWriteDoesNotOverwriteAnEditMadeMeanwhile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte("Host a\n"), 0o600)
	if err := writeIfUnchanged(p, "Host a\n", "new\n"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte("Host edited\n"), 0o600)
	if err := writeIfUnchanged(p, "Host a\n", "new\n"); err == nil || readFile(t, p) != "Host edited\n" {
		t.Fatalf("an edit made after the file was read was overwritten (%v)", err)
	}
}

// Two logins to one address may both open a browser (no lock is held while the member approves);
// the one that comes back second finds the device the first one made, and stops before the
// exchange, so one device is registered and the loser sends nothing.
func TestTwoLoginsToOneOriginRegisterOneDevice(t *testing.T) {
	f := newFake(t, false)
	a, _, aErr := testApp(t, f)
	b, _, _ := testApp(t, f)
	b.store = a.store // the same machine and directory
	release := make(chan struct{})
	opened := make(chan struct{})
	a.openBrowser = func(page string) error { close(opened); <-release; return browserApproves(t, f, page, nil) }
	var wg sync.WaitGroup
	var arc int
	wg.Add(1)
	go func() { defer wg.Done(); arc = a.runArgs("login", f.origin) }()
	<-opened
	if rc := b.runArgs("login", f.origin); rc != 0 {
		t.Fatalf("second login rc=%d", rc)
	}
	close(release)
	wg.Wait()
	if arc == 0 || !strings.Contains(aErr.String(), "nothing was registered") {
		t.Fatalf("the first login should have stopped: rc=%d stderr=%s", arc, aErr)
	}
	f.mu.Lock()
	n := len(f.devices)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d devices registered", n)
	}
	if _, err := a.store.loadKey(mustDevice(t, a, f.origin)); err != nil {
		t.Fatal(err)
	}
}

func mustDevice(t *testing.T, a *app, origin string) device {
	t.Helper()
	d, err := a.store.loadDevice(origin)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestTrustReplaceMustNameTheOfferedFingerprint(t *testing.T) {
	f, a, d := signedInUnpinned(t)
	if rc := a.runArgs("trust", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	old, _, _ := a.store.pinned(d.Alias)
	f.mu.Lock()
	f.hostKey = testHostKey(t)
	f.mu.Unlock()
	for _, fp := range []string{"SHA256:nope", fingerprintOfLine(old)} {
		if rc := a.runArgs("trust", f.origin, "--replace", fp); rc != exitRefused {
			t.Fatalf("--replace %s: rc=%d", fp, rc)
		}
		if got, _, _ := a.store.pinned(d.Alias); got != old {
			t.Fatal("the pin changed on a fingerprint the server did not offer")
		}
	}
}

func TestRelayEndsWhenTheServerGoesSilent(t *testing.T) {
	old := idleTimeout
	idleTimeout = 300 * time.Millisecond
	t.Cleanup(func() { idleTimeout = old })
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		<-release // never reads, never answers a ping
	}))
	t.Cleanup(ts.Close)
	t.Cleanup(func() { close(release) })
	stdin, feed := io.Pipe() // stays open, as ssh leaves it
	defer feed.Close()
	done := make(chan error, 1)
	go func() { done <- relayTo(t, "ws"+strings.TrimPrefix(ts.URL, "http"), stdin, io.Discard) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "nothing received") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a dead path left the relay hanging")
	}
}

func TestRelayEndsOnInterruptWhileStdinIsBlocked(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) {
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	})
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stdin, feed := io.Pipe()
	defer feed.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- relay(ctx, conn, stdin, io.Discard) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "interrupted") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Ctrl-C did not end the relay")
	}
}

func TestRelayEndsWhenTheServerClosesWhileStdinIsBlocked(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) { closeWith(c, websocket.CloseNormalClosure) })
	stdin, feed := io.Pipe()
	defer feed.Close()
	done := make(chan error, 1)
	go func() { done <- relayTo(t, url, stdin, io.Discard) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the relay waited for stdin after the server closed")
	}
}

func TestLogoutExitCodesFollowTheCause(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	// refused by the server
	f.mu.Lock()
	f.logoutSt = 403
	f.mu.Unlock()
	if rc := a.runArgs("logout", f.origin); rc != exitRefused {
		t.Errorf("refused: rc=%d", rc)
	}
	// helper too old
	f.mu.Lock()
	f.tooOld = true
	f.mu.Unlock()
	if rc := a.runArgs("logout", f.origin); rc != exitTooOld {
		t.Errorf("too old: rc=%d", rc)
	}
	f.mu.Lock()
	f.tooOld = false
	f.mu.Unlock()
	// unusable key
	if err := os.Chmod(filepath.Join(a.store.originDir(f.origin), "key"), 0o644); err == nil {
		if rc := a.runArgs("logout", f.origin); rc != exitNotReady {
			t.Errorf("key unusable: rc=%d", rc)
		}
		os.Chmod(filepath.Join(a.store.originDir(f.origin), "key"), 0o600)
	}
	// unreachable
	f.srv.Close()
	if rc := a.runArgs("logout", f.origin); rc != exitNetwork {
		t.Errorf("unreachable: rc=%d", rc)
	}
}

// A proxy that reflects the request (or any text the server sends) is not echoed to the terminal.
func TestServerBodiesAreNeverEchoed(t *testing.T) {
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	loginOK(t, a, f)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte("REFLECTED " + r.Header.Get("X-AF-SSH-Signature") + r.Header.Get("X-AF-SSH-Nonce")))
	}))
	t.Cleanup(srv.Close)
	d := mustDevice(t, a, f.origin)
	key, _ := a.store.loadKey(d)
	d.Origin = srv.URL
	res, err := a.signedCall(t.Context(), d, key, purposeTrust, "GET", "/ssh/hostkey")
	if err != nil {
		t.Fatal(err)
	}
	e := explainRefusal("trust", res)
	if strings.Contains(e.Error(), "REFLECTED") || !strings.Contains(e.Error(), "500") {
		t.Fatalf("message = %q", e)
	}
	if out.Len() > 0 && strings.Contains(out.String()+errOut.String(), "REFLECTED") {
		t.Fatal("echoed")
	}
}

// --- update ---------------------------------------------------------------------

// The fixture signs and names files with literals of its own: a changed prefix or name format in
// the helper must make the honest fixture fail, not follow along.
func TestUpdateWireLiteralsAreFixed(t *testing.T) {
	if releaseSignPrefix != "af-ssh-helper-release/v1\n" {
		t.Fatalf("release prefix = %q", releaseSignPrefix)
	}
	if expectedName("1.2.3", "linux", "amd64") != "af-ssh-helper_1.2.3_linux_amd64" || expectedName("1.2.3", "windows", "arm64") != "af-ssh-helper_1.2.3_windows_arm64.exe" {
		t.Fatal("file name format changed")
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	manifest := []byte(`{"version":"1.2.3","released":"2026-12-18T00:00:00Z","files":[]}`)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, append([]byte("af-ssh-helper-release/v1\n"), manifest...)))
	if _, err := verifyManifest(pub, manifest, []byte(sig)); err != nil {
		t.Fatalf("a manifest signed per the documented format is refused: %v", err)
	}
}

func TestUpdateRefusesWhenTheProgramChangedMeanwhile(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	// While the download is served, a newer update lands first.
	inner := r.srv.Config.Handler
	r.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/bin" {
			next := filepath.Join(filepath.Dir(exe), "other")
			os.WriteFile(next, []byte("newer binary from another channel"), 0o755)
			os.Rename(next, exe)
		}
		inner.ServeHTTP(w, req)
	})
	if rc := a.runArgs("update"); rc == 0 || !strings.Contains(a.errText(), "changed while") {
		t.Fatalf("rc=%d stderr=%s", rc, a.errText())
	}
	if readFile(t, exe) != "newer binary from another channel" {
		t.Fatal("the older release overwrote the newer one")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".af-ssh-helper-update-*")); len(left) != 0 {
		t.Fatal("download left behind")
	}
}

func TestWindowsReplaceReportsAFailedRestore(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "af.exe")
	os.WriteFile(exe, []byte("old"), 0o755)
	// A directory where the previous update's .old should be: it cannot be removed as a file.
	os.MkdirAll(filepath.Join(exe+".old", "x"), 0o755)
	if err := replaceBinary("windows", exe, filepath.Join(dir, "next")); err == nil || !strings.Contains(err.Error(), "previous update") {
		t.Fatalf("err = %v", err)
	}
	if readFile(t, exe) != "old" {
		t.Fatal("the program was touched")
	}
}

func TestSemverBuildMetadataIsValidated(t *testing.T) {
	for _, bad := range []string{"1.2.3+", "1.2.3+a..b", "1.2.3+a/b", "1.2.3+a b", "1.2.3+..", "1.2.3-rc.1+x_y"} {
		if _, ok := parseSemver(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	for _, good := range []string{"1.2.3+build.5", "1.2.3-rc.1+exp.sha-5114f85"} {
		if _, ok := parseSemver(good); !ok {
			t.Errorf("%q refused", good)
		}
	}
}

var _ = sha256.Sum256
var _ = hex.EncodeToString
var _ = json.Marshal

// --- round 2 --------------------------------------------------------------------

// Lines a user wrote before any Host or Match belong to every host. They must still apply to
// unrelated hosts after the block is added, and come back byte for byte after it is removed.
func TestGlobalSettingsKeepTheirScopeAndSurviveUninstall(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	cfg, _ := a.sshConfigPath()
	os.MkdirAll(filepath.Dir(cfg), 0o700)
	original := "ServerAliveInterval 42\nCompression yes\n\nHost work\n  User me\n"
	os.WriteFile(cfg, []byte(original), 0o600)
	if rc := a.runArgs("config", f.origin, "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d %s", rc, a.stderr)
	}
	for _, host := range []string{"unrelated-alias", "work", "af-workspace"} {
		if got := effectiveSSH(t, cfg, host)["serveraliveinterval"]; len(got) == 0 || got[0] != "42" {
			t.Errorf("%s: serveraliveinterval = %v, want 42", host, got)
		}
	}
	if got := effectiveSSH(t, cfg, "work")["user"]; got[0] != "me" {
		t.Errorf("work user = %v", got)
	}
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("uninstall rc=%d", rc)
	}
	if got := readFile(t, cfg); got != original {
		t.Fatalf("the config is not back to its original bytes:\n%q", got)
	}
}

func TestAnExtraKnownHostsCommandCannotAddATrustSource(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	cfg, _ := a.sshConfigPath()
	os.MkdirAll(filepath.Dir(cfg), 0o700)
	os.WriteFile(cfg, []byte("Host *\n  KnownHostsCommand /bin/echo %H ssh-ed25519 AAAA\n"), 0o600)
	a.runArgs("config", f.origin, "--write", "--yes")
	// ssh -G leaves the option out when it is "none"; what must not appear is the user's command.
	for _, v := range effectiveSSH(t, cfg, "af-workspace")["knownhostscommand"] {
		if v != "none" {
			t.Fatalf("knownhostscommand = %q", v)
		}
	}
}

func TestPlainHTTPIsOnlyForLoopbackAddresses(t *testing.T) {
	for _, o := range []string{"http://localhost:8080", "http://localhost", "http://LocalHost:1"} {
		if _, err := normalizeOrigin(o); err == nil {
			t.Errorf("%s accepted: a name is resolved by something other than this program", o)
		}
	}
	for _, o := range []string{"http://127.0.0.1:8080", "http://[::1]:8080", "http://127.1.2.3"} {
		if _, err := normalizeOrigin(o); err != nil {
			t.Errorf("%s: %v", o, err)
		}
	}
}

// A relay blocked in a write to a stdout that nobody reads still ends on a signal.
func TestInterruptEndsConnectWhenStdoutIsNotRead(t *testing.T) {
	f := newFake(t, false)
	f.stream = func(c *websocket.Conn) {
		for i := 0; i < 50; i++ {
			_ = c.WriteMessage(websocket.BinaryMessage, make([]byte, 32<<10))
		}
		time.Sleep(5 * time.Second)
	}
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	pr, pw := io.Pipe() // nobody reads pr
	a.stdout = pw
	a.stdin = strings.NewReader("")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- a.run(ctx, []string{"connect", f.origin}) }()
	time.Sleep(500 * time.Millisecond)
	cancel()
	select {
	case rc := <-done:
		if rc == 0 {
			t.Fatal("an interrupted connect reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not end connect while stdout was blocked")
	}
	_ = pr
}

// The installed program is identified before the manifest is fetched: a newer release installed
// by another process while this one waits for the manifest must not be overwritten.
func TestUpdateSnapshotIsTakenBeforeTheManifest(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	inner := r.srv.Config.Handler
	r.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/manifest.json" {
			next := filepath.Join(filepath.Dir(exe), "other")
			os.WriteFile(next, []byte("newer binary from another channel"), 0o755)
			os.Rename(next, exe)
		}
		inner.ServeHTTP(w, req)
	})
	if rc := a.runArgs("update"); rc == 0 {
		t.Fatalf("rc=%d", rc)
	}
	if readFile(t, exe) != "newer binary from another channel" {
		t.Fatal("an older release overwrote the newer one")
	}
}

// Reading and deleting verify the whole helper folder: a linked origins folder is never followed,
// so uninstall cannot delete what a link points at, and connect creates nothing.
func TestLinkedFoldersAreNeverFollowedOrDeletedThrough(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	victim := filepath.Join(t.TempDir(), "victim")
	os.MkdirAll(filepath.Join(victim, "x"), 0o700)
	os.WriteFile(filepath.Join(victim, "x", "key"), []byte("not yours"), 0o600)
	os.WriteFile(filepath.Join(victim, "x", "device.json"), []byte("{}"), 0o600)
	origins := filepath.Join(a.store.root, "origins")
	os.Rename(origins, origins+".real")
	if err := os.Symlink(victim, origins); err != nil {
		t.Skip("no symlinks")
	}
	if _, err := a.store.loadDevice(d.Origin); err == nil || err == errNotSignedIn {
		t.Fatalf("loadDevice followed a linked folder: %v", err)
	}
	if rc := a.runArgs("uninstall"); rc == 0 {
		// uninstall may succeed but must not have touched the link target
	}
	for _, n := range []string{"key", "device.json"} {
		if _, err := os.Stat(filepath.Join(victim, "x", n)); err != nil {
			t.Fatalf("uninstall deleted %s through a link", n)
		}
	}
}

func TestConnectCreatesNothingWhenNotSignedIn(t *testing.T) {
	a, _, _ := testApp(t, nil)
	if rc := a.runArgs("connect", "https://af.example.com"); rc != exitNotReady {
		t.Fatalf("rc=%d", rc)
	}
	if _, err := os.Stat(a.store.root); !os.IsNotExist(err) {
		t.Fatal("a read-only command created the helper's folder")
	}
}

func TestUninstallLeavesLockFilesAlone(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	lock := filepath.Join(a.store.root, "known_hosts.lock")
	loginLock := filepath.Join(a.store.originDir(f.origin), "login.lock")
	if !fileExists(loginLock) {
		t.Fatal("the login lock was never created")
	}
	if !fileExists(lock) {
		t.Fatal("the pin lock was never created")
	}
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatal(rc)
	}
	if !fileExists(lock) || !fileExists(loginLock) {
		t.Fatal("uninstall deleted a lock file: a holder's lock would stop excluding the next process")
	}
	if fileExists(a.store.knownHostsPath()) {
		t.Fatal("known_hosts is still there")
	}
}

// --- round 3 --------------------------------------------------------------------

func TestUninstallAndLogoutWaitForALoginInProgress(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	hold, err := a.store.lockOrigin(a.store.originDir(f.origin), 0, true) // a login is in the browser
	if err != nil {
		t.Fatal(err)
	}
	if rc := a.runArgs("uninstall"); rc == 0 {
		t.Fatal("uninstall deleted files under a login in progress")
	}
	if rc := a.runArgs("logout", "--local", f.origin); rc == 0 {
		t.Fatal("logout --local deleted files under a login in progress")
	}
	if _, err := a.store.loadKey(d); err != nil {
		t.Fatalf("the key was deleted: %v", err)
	}
	hold()
	if rc := a.runArgs("logout", "--local", f.origin); rc != 0 {
		t.Fatalf("after the login finished: rc=%d", rc)
	}
}

func TestALinkedLockFileIsNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reparse points are refused by the folder check")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	os.WriteFile(target, nil, 0o600)
	link := filepath.Join(dir, "x.lock")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks")
	}
	if _, err := lockPath(link, 0, true); err == nil {
		t.Fatal("a symlinked lock file was opened")
	}
}

func TestUpdateRefusesAProgramReplacedAfterThisProcessStarted(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	st, _ := os.Stat(exe)
	a.startInfo = st
	next := filepath.Join(filepath.Dir(exe), "other")
	os.WriteFile(next, []byte("newer binary"), 0o755)
	os.Rename(next, exe) // installed after we began running
	if rc := a.runArgs("update"); rc == 0 || readFile(t, exe) != "newer binary" || r.hits["manifest"] != 0 {
		t.Fatalf("rc=%d manifest hits=%d", rc, r.hits["manifest"])
	}
}

// The lock is shared by everything that can replace the program, whatever configuration folder
// each process was given.
func TestUpdateLockIsSharedAcrossConfigFolders(t *testing.T) {
	old := updateLockWait
	updateLockWait = 200 * time.Millisecond
	t.Cleanup(func() { updateLockWait = old })
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	other, _, _ := testApp(t, nil) // another config folder
	_ = other
	hold, err := lockPath(updateLockPath(exe), 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	if rc := a.runArgs("update"); rc == 0 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d: an update ran while another held the program's lock", rc)
	}
}

func TestKnownHostsWithAnyOtherLineIsRefused(t *testing.T) {
	k := testHostKey(t)
	blob := strings.Fields(k)[1]
	for name, extra := range map[string]string{
		"wildcard":        "* " + k,
		"host list":       "a,b " + k,
		"hashed":          "|1|abc|def " + k,
		"cert authority":  "@cert-authority * " + k,
		"revoked marker":  "@revoked other " + k,
		"negation":        "!x " + k,
		"other key type":  "other ssh-rsa " + blob,
		"comment on line": "other " + k + " comment",
		"truncated key":   "other ssh-ed25519 AAAA",
	} {
		s := &store{root: t.TempDir()}
		os.Chmod(s.root, 0o700)
		content := "mine " + k + "\n" + extra + "\n"
		if err := writeSecret(s.knownHostsPath(), []byte(content)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.pinned("mine"); err == nil {
			t.Errorf("%s: a pin was reported although another line could make OpenSSH accept a different key", name)
		}
		if err := s.pin("another", testHostKey(t), nil); err == nil {
			t.Errorf("%s: a pin was written into a file with a foreign line", name)
		}
		if readFile(t, s.knownHostsPath()) != content {
			t.Errorf("%s: the file was changed", name)
		}
	}
	// Comments and blank lines are fine.
	s := &store{root: t.TempDir()}
	os.Chmod(s.root, 0o700)
	writeSecret(s.knownHostsPath(), []byte("# note\n\nmine "+k+"\n"))
	if got, has, err := s.pinned("mine"); err != nil || !has || got != k {
		t.Fatal(got, has, err)
	}
}

func TestAnOversizedKnownHostsIsNotCutAndWrittenBack(t *testing.T) {
	s := &store{root: t.TempDir()}
	os.Chmod(s.root, 0o700)
	k := testHostKey(t)
	big := strings.Repeat("# padding padding padding padding padding padding\n", 30000) + "late " + k + "\n"
	if err := writeSecret(s.knownHostsPath(), []byte(big)); err != nil {
		t.Fatal(err)
	}
	if err := s.pin("new", testHostKey(t), nil); err == nil {
		t.Fatal("pin accepted an oversized file")
	}
	if readFile(t, s.knownHostsPath()) != big {
		t.Fatal("the file was truncated")
	}
}

// --- final round ----------------------------------------------------------------

func TestWindowsLockFileAttributesRefuseLinksAndFolders(t *testing.T) {
	for attrs, want := range map[uint32]bool{
		0x80:         false, // normal
		0x20:         false, // archive
		0x400:        true,  // reparse point: symlink, junction, mount point
		0x400 | 0x20: true,
		0x10:         true, // directory
	} {
		if got := notPlainFile(attrs); got != want {
			t.Errorf("notPlainFile(%#x) = %v, want %v", attrs, got, want)
		}
	}
}

// The origin's lock is held while the server is asked, so a second command cannot swap the device.
func TestLogoutHoldsTheOriginLockWhileTheServerIsAsked(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	var during error
	f.onLogout = func() {
		rel, err := a.store.lockOrigin(a.store.originDir(f.origin), 0, false)
		if err == nil {
			rel()
		}
		during = err
	}
	if rc := a.runArgs("logout", f.origin); rc != 0 {
		t.Fatalf("rc=%d %s", rc, a.stderr)
	}
	if during == nil {
		t.Fatal("the origin was not locked while the server was being asked")
	}
}

// A login that completes after uninstall listed the origins is revoked, not just deleted.
func TestUninstallRevokesADeviceItFindsUnderTheLock(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	if rc := a.runArgs("uninstall"); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	f.mu.Lock()
	revoked := f.revoked[d.DeviceID]
	f.mu.Unlock()
	if !revoked {
		t.Fatal("the device was deleted locally without being revoked")
	}
}

func TestUninstallStopsWhileALoginHoldsTheFirstLoginLock(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	dir := a.store.originDir(f.origin)
	hold, err := a.store.lockOrigin(dir, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	if rc := a.runArgs("uninstall"); rc == 0 {
		t.Fatal("uninstall went on past an origin that is being worked on")
	}
	if fileExists(a.exe) == false {
		t.Fatal("the program was deleted although uninstall stopped")
	}
}

func TestUninstallWaitsForAnUpdateBeforeDeletingTheProgram(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	hold, err := lockPath(updateLockPath(a.exe), 0, true)
	if err != nil {
		t.Fatal(err)
	}
	defer hold()
	a.runArgs("uninstall")
	if !fileExists(a.exe) {
		t.Fatal("the program was deleted under a running update")
	}
}

func TestUpdateNeedsAKnownStartingFile(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	a.startInfo = nil
	if rc := a.runArgs("update"); rc == 0 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d", rc)
	}
	if r.hits["manifest"] != 0 {
		t.Fatal("the network was used before the program was identified")
	}
	if !strings.Contains(fmt.Sprint(a.stderr), "cannot tell which program") {
		t.Fatalf("stderr = %v", a.stderr)
	}
}

func TestAPinThatWouldGrowTheFilePastTheLimitIsRefused(t *testing.T) {
	s := &store{root: t.TempDir()}
	os.Chmod(s.root, 0o700)
	k := testHostKey(t)
	line := "mine " + k + "\n"
	pad := strings.Repeat("#", maxPrivateFile-len(line)-1) + "\n"
	content := pad + line
	if len(content) > maxPrivateFile {
		t.Fatal("test setup is over the limit")
	}
	writeSecret(s.knownHostsPath(), []byte(content))
	if err := s.pin("other", testHostKey(t), nil); err == nil {
		t.Fatal("a pin was written that the next read would refuse")
	}
	if readFile(t, s.knownHostsPath()) != content {
		t.Fatal("the file was changed")
	}
}

// --- hidden test-path commands ------------------------------------------------------

func TestHiddenRelayCommandsAreNotInUsageOrConfig(t *testing.T) {
	for _, w := range []string{"ws", "tcp"} {
		for _, line := range strings.Split(usage, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), w+" ") {
				t.Errorf("usage mentions %q: %s", w, line)
			}
		}
	}
	blk, _ := sshBlock("n", "https://af.example.com", "/bin/af-ssh-helper", "/k", "/key", "alias", "linux")
	if strings.Contains(blk, " ws ") || strings.Contains(blk, " tcp ") {
		t.Fatalf("the config block names a test-only command:\n%s", blk)
	}
}

func TestHiddenWSRefusesCleartextToAnotherMachine(t *testing.T) {
	a, _, _ := testApp(t, nil)
	for u, msg := range map[string]string{"ws://203.0.113.5:80/x": "only allowed to this machine", "ws://example.com/x": "only allowed to this machine", "http://127.0.0.1/x": "unsupported URL scheme"} {
		a.stderr = &bytes.Buffer{}
		if rc := a.runArgs("ws", u); rc == 0 || !strings.Contains(fmt.Sprint(a.stderr), msg) {
			t.Errorf("%s: rc=%d stderr=%v", u, rc, a.stderr)
		}
	}
	for _, u := range []string{"ws://127.0.0.1:1/x", "ws://localhost:1/x", "ws://[::1]:1/x", "wss://example.com/x"} {
		if err := checkTestURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestHiddenWSRelaysStdinAndStdout(t *testing.T) {
	url := wsServer(t, func(c *websocket.Conn) {
		_, data, err := c.ReadMessage()
		if err != nil {
			return
		}
		_ = c.WriteMessage(websocket.BinaryMessage, append([]byte("got:"), data...))
		closeWith(c, websocket.CloseNormalClosure)
	})
	a, _, _ := testApp(t, nil)
	stdin, feed := io.Pipe()
	defer feed.Close()
	var out bytes.Buffer
	a.stdin, a.stdout = stdin, &out
	go feed.Write([]byte("hello"))
	if rc := a.runArgs("ws", url); rc != 0 {
		t.Fatalf("rc=%d %v", rc, a.stderr)
	}
	if out.String() != "got:hello" {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestHiddenTCPRelaysStdinAndStdout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b, _ := io.ReadAll(c)
		c.Write(append([]byte("echo:"), b...))
	}()
	a, _, _ := testApp(t, nil)
	var out bytes.Buffer
	a.stdin, a.stdout = strings.NewReader("ping"), &out
	if rc := a.runArgs("tcp", ln.Addr().String()); rc != 0 {
		t.Fatalf("rc=%d %v", rc, a.stderr)
	}
	if out.String() != "echo:ping" {
		t.Fatalf("stdout = %q", out.String())
	}
}

// --- version --json -----------------------------------------------------------------

func TestVersionJSONIsOneFixedLine(t *testing.T) {
	t.Setenv("AF_SSH_HELPER_UPDATE_URL", "https://override.example.com/m.json")
	a, out, errb := testApp(t, nil)
	a.version, a.releaseKey, a.builtURL = "1.2.3", "KEY=", "https://dl.example.com/manifest.json"
	a.latest = "9.9.9" // a newer release is known; no notice may appear
	if rc := a.runArgs("version", "--json"); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	want := `{"version":"1.2.3","releaseKey":"KEY=","updateURL":"https://dl.example.com/manifest.json"}` + "\n"
	if fmt.Sprint(out) != want {
		t.Fatalf("stdout = %q", fmt.Sprint(out))
	}
	if fmt.Sprint(errb) != "" {
		t.Fatalf("stderr = %q", fmt.Sprint(errb))
	}
}

func TestVersionJSONEmptyWhenNotSet(t *testing.T) {
	a, out, _ := testApp(t, nil)
	a.version, a.releaseKey, a.builtURL = "dev", "", ""
	a.runArgs("version", "--json")
	if want := `{"version":"dev","releaseKey":"","updateURL":""}` + "\n"; fmt.Sprint(out) != want {
		t.Fatalf("stdout = %q", fmt.Sprint(out))
	}
}

func TestPlainVersionIsUnchangedAndOtherArgumentsAreRefused(t *testing.T) {
	a, out, _ := testApp(t, nil)
	a.version = "1.2.3"
	a.latest = "9.9.9"
	if rc := a.runArgs("version"); rc != 0 || fmt.Sprint(out) != fmt.Sprintf("af-ssh-helper 1.2.3 (%s/%s)\n", a.goos, a.goarch) {
		t.Fatalf("rc=%d stdout=%q", rc, fmt.Sprint(out))
	}
	for _, args := range [][]string{{"version", "--yaml"}, {"version", "--json", "x"}, {"version", "x"}} {
		b, bout, _ := testApp(t, nil)
		if rc := b.runArgs(args...); rc != exitUsage || fmt.Sprint(bout) != "" {
			t.Errorf("%v: rc=%d stdout=%q", args, rc, fmt.Sprint(bout))
		}
	}
}
