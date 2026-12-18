package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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

func TestTwoLoginsToOneOriginRegisterOneDevice(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	b, _, bErr := testApp(t, f)
	b.store = a.store // the same machine and directory
	release := make(chan struct{})
	a.openBrowser = func(page string) error { <-release; return browserApproves(t, f, page, nil) }
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); a.runArgs("login", f.origin) }()
	// Wait for the first to hold the lock.
	deadline := time.Now().Add(5 * time.Second)
	for len(f.requests("")) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		if _, err := os.Stat(filepath.Join(a.store.originDir(f.origin), "login.lock")); err == nil {
			break
		}
	}
	if rc := b.runArgs("login", f.origin); rc == 0 || !strings.Contains(bErr.String(), "in progress") {
		t.Fatalf("second login rc=%d stderr=%s", rc, bErr)
	}
	close(release)
	wg.Wait()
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
