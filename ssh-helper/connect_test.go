package main

import (
	"crypto/ed25519"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// connectWith runs `connect` with the given stdin text, closing stdin after the first echo.
func connectOnce(t *testing.T, a *app, origin, input string) int {
	t.Helper()
	pr, pw := io.Pipe()
	a.stdin = pr
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = pw.Write([]byte(input))
		time.Sleep(200 * time.Millisecond)
		pw.Close()
	}()
	rc := a.runArgs("connect", origin)
	pr.Close() // a connect that failed early never reads: release the writer
	wg.Wait()
	return rc
}

func TestConnectRelaysSSHBytesAndNothingElse(t *testing.T) {
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	loginOK(t, a, f)
	out.Reset()
	if rc := connectOnce(t, a, f.origin, "SSH-2.0-x\r\n"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if out.String() != "echo:SSH-2.0-x\r\n" {
		t.Fatalf("stdout = %q: it must carry the stream and nothing else", out)
	}
	if errOut.Len() != 0 {
		t.Fatalf("stderr = %q: a working ProxyCommand must stay silent", errOut)
	}
	reqs := f.requests("/ssh/stream")
	if len(reqs) != 1 || reqs[0].helper != "af-ssh-helper/1.0.0 (linux/amd64)" {
		t.Fatalf("stream requests = %+v", reqs)
	}
	if ahead := time.Until(time.Unix(reqs[0].expires, 0)); ahead < 10*time.Second || ahead > 25*time.Second {
		t.Fatalf("the expiry is %v ahead, want about 20 s", ahead)
	}
}

func TestConnectReportsRevocationDuringAStreamAndOnReconnect(t *testing.T) {
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	d := loginOK(t, a, f)
	f.mu.Lock()
	f.stream = func(c *websocket.Conn) {
		if _, _, err := c.ReadMessage(); err != nil {
			t.Errorf("read open stream: %v", err)
			return
		}
		f.mu.Lock()
		f.revoked[d.DeviceID] = true
		f.mu.Unlock()
		if err := c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(4403, "device_revoked"), time.Now().Add(time.Second)); err != nil {
			t.Errorf("send revocation: %v", err)
		}
	}
	f.mu.Unlock()

	want := "af-ssh-helper: this device was revoked.\n\n" +
		"1. Remove this device's key from this computer:\n\n  af-ssh-helper logout --local " + f.origin + "\n\n" +
		"2. Sign in again:\n\n  af-ssh-helper login " + f.origin + "\n\n"
	for _, phase := range []string{"open stream", "reconnect"} {
		out.Reset()
		errOut.Reset()
		if rc := connectOnce(t, a, f.origin, "SSH-2.0-x\r\n"); rc != exitRefused || errOut.String() != want || out.Len() != 0 {
			t.Errorf("%s: rc=%d stderr=%q stdout=%q, want rc=%d stderr=%q and no stdout", phase, rc, errOut, out, exitRefused, want)
		}
	}
}

func TestEveryConnectionUsesAFreshNonce(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	for i := 0; i < 2; i++ {
		if rc := connectOnce(t, a, f.origin, "x"); rc != 0 {
			t.Fatalf("connect %d: rc=%d", i, rc)
		}
	}
	reqs := f.requests("/ssh/stream")
	if len(reqs) != 2 || reqs[0].nonce == reqs[1].nonce || len(reqs[0].nonce) != 22 {
		t.Fatalf("nonces = %+v", reqs)
	}
}

func TestSignHeadersNeverRepeatANonce(t *testing.T) {
	_, priv, _ := newTestKey(t)
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		h, err := signHeaders(priv, purposeConnect, "https://x", "GET", "/ssh/stream", "d", time.Now(), 0)
		if err != nil {
			t.Fatal(err)
		}
		n := h.Get("X-AF-SSH-Nonce")
		if seen[n] || len(n) != 22 {
			t.Fatalf("nonce %q repeated or the wrong size", n)
		}
		seen[n] = true
	}
}

func TestConnectCorrectsASlowClockOnce(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	f.setSkew(40 * time.Second) // the helper's clock is 40 s slow: a 20 s expiry is in the server's past
	if rc := connectOnce(t, a, f.origin, "x"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	reqs := f.requests("/ssh/stream")
	if len(reqs) != 2 || reqs[0].nonce == reqs[1].nonce {
		t.Fatalf("want one refused attempt then one retry with a new nonce, got %+v", reqs)
	}
}

func TestConnectRetriesTheClockAtMostOnce(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	f.mu.Lock()
	f.revoked[d.DeviceID] = true
	f.mu.Unlock()
	f.setSkew(40 * time.Second)
	if rc := connectOnce(t, a, f.origin, "x"); rc != exitRefused {
		t.Fatalf("rc=%d", rc)
	}
	if n := len(f.requests("/ssh/stream")); n != 2 {
		t.Fatalf("%d attempts, want 2 (one retry)", n)
	}
}

func TestConnectRefusesWhenNothingIsPinned(t *testing.T) {
	f := newFake(t, false)
	f.hostSt = "never"
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	before := len(f.requests(""))
	if rc := connectOnce(t, a, f.origin, "x"); rc != exitNotReady {
		t.Fatalf("rc=%d", rc)
	}
	if !strings.Contains(errOut.String(), "af-ssh-helper trust") {
		t.Errorf("stderr = %q", errOut)
	}
	if len(f.requests("")) != before {
		t.Fatal("connect reached the server although nothing is pinned")
	}
}

func TestConnectNeverWritesAnything(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	home := filepath.Dir(a.store.root)
	before := snapshot(t, home)
	if rc := connectOnce(t, a, f.origin, "x"); rc != 0 {
		t.Fatal(rc)
	}
	f.mu.Lock()
	f.revoked[d.DeviceID] = true
	f.mu.Unlock()
	if rc := connectOnce(t, a, f.origin, "x"); rc == 0 {
		t.Fatal("a revoked device connected")
	}
	if after := snapshot(t, home); !reflect.DeepEqual(before, after) {
		t.Fatal("connect changed files under the helper's directory (known_hosts must never be written from a connection)")
	}
}

func TestConnectRefusesAKeyOthersCanRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do nothing on Windows; the access-list decision is tested in TestACL*")
	}
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	d := loginOK(t, a, f)
	if err := os.Chmod(filepath.Join(a.store.originDir(f.origin), "key"), 0o640); err != nil {
		t.Fatal(err)
	}
	before := len(f.requests(""))
	if rc := connectOnce(t, a, f.origin, "x"); rc != exitNotReady || !strings.Contains(errOut.String(), "refusing to use the device key") {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if len(f.requests("")) != before {
		t.Fatal("a signature was made with a key that others can read")
	}
	_ = d
}

func TestNoRequestIsSignedForAnInsecureOrigin(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	key, err := a.store.loadKey(d)
	if err != nil {
		t.Fatal(err)
	}
	bad := d
	bad.Origin = "http://af.example.com"
	if _, err := a.signedCall(t.Context(), bad, key, purposeTrust, "GET", "/ssh/hostkey"); err == nil || !strings.Contains(err.Error(), "refusing to send a signed request") {
		t.Fatalf("signedCall err = %v", err)
	}
	if _, err := a.dialStream(t.Context(), bad, key); err == nil || !strings.Contains(err.Error(), "refusing to send a signed request") {
		t.Fatalf("dialStream err = %v", err)
	}
	if _, err := a.exchange(t.Context(), "http://af.example.com", "code", key.Public().(ed25519.PublicKey), key); err == nil || !strings.Contains(err.Error(), "refusing to send the sign-in signature") {
		t.Fatalf("exchange err = %v", err)
	}
}

func TestARedirectIsNeverFollowed(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	other := newFake(t, false)
	redir := newRedirector(t, other.origin+"/ssh/hostkey")
	d2 := d
	d2.Origin = redir
	key, _ := a.store.loadKey(d)
	res, err := a.signedCall(t.Context(), d2, key, purposeTrust, "GET", "/ssh/hostkey")
	if err != nil {
		t.Fatal(err)
	}
	if res.status != 302 || len(other.requests("")) != 0 {
		t.Fatalf("status=%d, requests to the redirect target=%d: the signature must stay on its origin", res.status, len(other.requests("")))
	}
}

func TestConnectExplainsRefusals(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	for _, tc := range []struct {
		status int
		code   string
		want   string
		rc     int
	}{
		{409, "workspace_not_running", "not running", exitRefused},
		{503, "host_key_changed", "host key changed", exitRefused},
		{403, "forbidden", "not allowed", exitRefused},
		{404, "", "does not serve Workspace SSH", exitRefused},
	} {
		f.mu.Lock()
		f.streamSt, f.streamCode = tc.status, tc.code
		f.mu.Unlock()
		errOut.Reset()
		if rc := connectOnce(t, a, f.origin, "x"); rc != tc.rc || !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("%d %s: rc=%d stderr=%q", tc.status, tc.code, rc, errOut)
		}
	}
}

func TestConnectToAnUnreachableServerIsANetworkError(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	f.srv.Close()
	if rc := connectOnce(t, a, f.origin, "x"); rc != exitNetwork || !strings.Contains(errOut.String(), "cannot reach") {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
}

func TestHelperTooOldPrintsMinLatestAndTheUpdateCommand(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	f.mu.Lock()
	f.tooOld = true
	f.mu.Unlock()
	for _, cmd := range [][]string{{"connect", f.origin}, {"trust", f.origin}, {"logout", f.origin}} {
		errOut.Reset()
		a.out().Reset()
		rc := a.runArgs(cmd...)
		combined := errOut.String() + a.out().String()
		if rc == 0 || !strings.Contains(combined, "9.0.0") || !strings.Contains(combined, "9.1.0") || !strings.Contains(combined, "af-ssh-helper update") {
			t.Errorf("%v: rc=%d output=%q", cmd, rc, combined)
		}
	}
	if _, err := a.store.loadDevice(f.origin); err != nil {
		t.Fatal("a too-old logout deleted the key without a confirmation")
	}
}

func TestTheNewestVersionNoticeNeverRidesOnAWorkingConnect(t *testing.T) {
	f := newFake(t, false)
	f.latest = "9.9.9"
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	if !strings.Contains(errOut.String(), "9.9.9 is available") {
		t.Fatalf("login did not print the notice: %q", errOut)
	}
	errOut.Reset()
	if rc := connectOnce(t, a, f.origin, "x"); rc != 0 || errOut.Len() != 0 {
		t.Fatalf("rc=%d stderr=%q: a working connect must stay silent", rc, errOut)
	}
	f.mu.Lock()
	f.streamSt, f.streamCode = 409, "workspace_not_running"
	f.mu.Unlock()
	if rc := connectOnce(t, a, f.origin, "x"); rc == 0 || !strings.Contains(errOut.String(), "9.9.9 is available") {
		t.Fatalf("a failed connect should carry the notice: rc=%d stderr=%q", rc, errOut)
	}
	// Equal or older than ours: no notice.
	f.mu.Lock()
	f.latest = "1.0.0"
	f.mu.Unlock()
	errOut.Reset()
	a.runArgs("trust", f.origin)
	if strings.Contains(errOut.String(), "available") {
		t.Fatalf("notice for a version that is not newer: %q", errOut)
	}
}

func TestConnectUsageAndUnknownCommands(t *testing.T) {
	a, _, errOut := testApp(t, nil)
	for _, args := range [][]string{nil, {"connect"}, {"connect", "a", "b"}, {"frobnicate"}} {
		errOut.Reset()
		rc := a.runArgs(args...)
		if rc != exitUsage || errOut.Len() == 0 {
			t.Errorf("%v: rc=%d stderr=%q", args, rc, errOut)
		}
	}
	if rc := a.runArgs("connect", "https://af.example.com"); rc != exitNotReady {
		t.Errorf("connect when not signed in: rc=%d", rc)
	}
	if rc := a.runArgs("version"); rc != 0 || !strings.Contains(a.out().String(), "af-ssh-helper 1.0.0 (linux/amd64)") {
		t.Errorf("version: rc=%d out=%q", rc, a.out())
	}
}

// A clock correction works for every signed route, and is tried once whatever the answer.
func TestTrustAndLogoutCorrectASlowClockOnce(t *testing.T) {
	for _, cmd := range []string{"trust", "logout"} {
		f := newFake(t, false)
		a, _, _ := testApp(t, f)
		d := loginOK(t, a, f)
		f.setSkew(40 * time.Second)
		path := map[string]string{"trust": "/ssh/hostkey", "logout": "/ssh/logout"}[cmd]
		before := len(f.requests(path))
		if rc := a.runArgs(cmd, f.origin); rc != 0 {
			t.Fatalf("%s: rc=%d stderr=%s", cmd, rc, a.stderr)
		}
		if n := len(f.requests(path)) - before; n != 2 {
			t.Errorf("%s: %d requests, want a refusal and one retry", cmd, n)
		}
		// With a device the server will not accept, the retry happens once and no more.
		f2 := newFake(t, false)
		b, _, _ := testApp(t, f2)
		d2 := loginOK(t, b, f2)
		f2.mu.Lock()
		delete(f2.devices, d2.DeviceID)
		f2.mu.Unlock()
		f2.setSkew(40 * time.Second)
		before = len(f2.requests(path))
		b.runArgs(cmd, f2.origin)
		if n := len(f2.requests(path)) - before; n != 2 {
			t.Errorf("%s with an unknown device: %d requests, want exactly 2", cmd, n)
		}
		_ = d
	}
}
