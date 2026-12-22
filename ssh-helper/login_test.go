package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoginRegistersADeviceAndStoresItPrivately(t *testing.T) {
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	d := loginOK(t, a, f)

	if d.DeviceID == "" || d.Origin != f.origin || d.Alias != hostAlias(f.origin) {
		t.Fatalf("device = %+v", d)
	}
	key := filepath.Join(a.store.originDir(f.origin), "key")
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(key)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("key mode = %v (%v), want 0600", fi.Mode().Perm(), err)
		}
	}
	if _, err := a.store.loadKey(d); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "af-ssh-helper config") {
		t.Errorf("the next step is not printed:\n%s", out)
	}
	if errOut.Len() != 0 {
		t.Errorf("stderr = %q", errOut)
	}
	// The key never reaches the terminal.
	secret, _ := os.ReadFile(key)
	for _, s := range []string{out.String(), errOut.String()} {
		if strings.Contains(s, "PRIVATE KEY") || strings.Contains(s, strings.TrimSpace(string(secret))) {
			t.Fatal("the private key was printed")
		}
	}
	if got := f.requests("/ssh/login/exchange"); len(got) != 1 {
		t.Fatalf("exchange requests = %d", len(got))
	}
}

func TestLoginPinsTheHostKeyOnlyWhenNothingIsPinned(t *testing.T) {
	f := newFake(t, false)
	a, out, _ := testApp(t, f)
	loginOK(t, a, f)
	alias := hostAlias(f.origin)
	got, has, _ := a.store.pinned(alias)
	if !has || got != f.hostKey {
		t.Fatalf("pinned = %q (%v), want the server's key", got, has)
	}
	if !strings.Contains(out.String(), "Host key pinned: SHA256:") {
		t.Errorf("stdout:\n%s", out)
	}

	// A second login with a different key on the server must not touch the pin.
	if rc := a.runArgs("logout", "--local", f.origin); rc != 0 {
		t.Fatal(rc)
	}
	f.mu.Lock()
	f.hostKey = testHostKey(t)
	f.mu.Unlock()
	loginOK(t, a, f)
	if got2, _, _ := a.store.pinned(alias); got2 != got {
		t.Fatalf("login changed the pin: %q -> %q", got, got2)
	}
}

func TestLoginWithAnUnstartedWorkspacePinsNothingAndSaysWhatToDo(t *testing.T) {
	f := newFake(t, false)
	f.hostSt = "never"
	a, out, _ := testApp(t, f)
	d := loginOK(t, a, f)
	if _, has, _ := a.store.pinned(d.Alias); has {
		t.Fatal("something was pinned")
	}
	if !strings.Contains(out.String(), "af-ssh-helper trust") {
		t.Errorf("no hint to run trust:\n%s", out)
	}
}

func TestLoginRefusesAnAddressThatWouldSendTheSignatureInClear(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	opened := false
	a.openBrowser = func(string) error { opened = true; return nil }
	for _, bad := range []string{"http://af.example.com", "http://10.0.0.5", "http://127.0.0.1.evil.example", "ftp://x", "https://user@af.example.com", "https://af.example.com/path", "https://af.example.com?x=1"} {
		if rc := a.runArgs("login", bad); rc != exitUsage {
			t.Errorf("login %s: rc=%d, want %d (%s)", bad, rc, exitUsage, errOut)
		}
	}
	if opened {
		t.Fatal("a browser was opened for a refused address")
	}
	if n := len(f.requests("")); n != 0 {
		t.Fatalf("%d requests reached the server", n)
	}
}

func TestLoginOverHTTPSWithATLSServer(t *testing.T) {
	f := newFake(t, true)
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	if errOut.Len() != 0 {
		t.Fatal(errOut)
	}
	if !strings.HasPrefix(f.origin, "https://") {
		t.Fatal(f.origin)
	}
}

// The callback only takes the state this attempt made: a page or process that guesses the port
// cannot complete or cancel the sign-in.
func TestLoginCallbackChecksTheState(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	var wrongStatus int
	a.openBrowser = func(page string) error {
		return browserApproves(t, f, page, func(cb, state, code string) {
			resp, err := http.Get(cb + "?" + url.Values{"code": {code}, "state": {"not-the-state-not-the-state"}}.Encode())
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			wrongStatus = resp.StatusCode
			resp, err = http.Get(cb + "?" + url.Values{"code": {code}, "state": {state}}.Encode())
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
		})
	}
	loginOK(t, a, f)
	if wrongStatus != http.StatusBadRequest {
		t.Fatalf("a wrong state answered %d, want 400", wrongStatus)
	}
}

func TestCallbackHandlerRefusesWhatIsNotExactlyTheCallback(t *testing.T) {
	codes := make(chan string, 1)
	h := callbackHandler("the-state-of-this-attempt", 4321, codes)
	try := func(method, target, host string) int {
		r := httptest.NewRequest(method, target, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	good := "/callback?code=afssh_code_abc&state=the-state-of-this-attempt"
	for name, c := range map[string]int{
		"wrong host (DNS rebinding)": try("GET", good, "evil.example:4321"),
		"wrong port in host":         try("GET", good, "127.0.0.1:1"),
		"wrong path":                 try("GET", "/other?code=x&state=the-state-of-this-attempt", "127.0.0.1:4321"),
		"post":                       try("POST", good, "127.0.0.1:4321"),
		"no state":                   try("GET", "/callback?code=x", "127.0.0.1:4321"),
		"repeated state":             try("GET", good+"&state=the-state-of-this-attempt", "127.0.0.1:4321"),
		"empty code":                 try("GET", "/callback?code=&state=the-state-of-this-attempt", "127.0.0.1:4321"),
		"odd code":                   try("GET", "/callback?code=a%20b&state=the-state-of-this-attempt", "127.0.0.1:4321"),
	} {
		if c != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, c)
		}
	}
	select {
	case <-codes:
		t.Fatal("a refused request delivered a code")
	default:
	}
	if c := try("GET", good, "127.0.0.1:4321"); c != http.StatusOK {
		t.Fatalf("the real callback: %d", c)
	}
	if c := try("GET", good, "127.0.0.1:4321"); c == http.StatusOK {
		t.Fatal("a second code was accepted")
	}
	if got := <-codes; got != "afssh_code_abc" {
		t.Fatalf("code = %q", got)
	}
}

func TestLoginTimesOutWithoutApproval(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	a.loginTimeout = 300 * time.Millisecond
	a.openBrowser = func(string) error { return nil }
	if rc := a.runArgs("login", f.origin); rc == 0 || !strings.Contains(errOut.String(), "timed out") {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if _, err := a.store.loadDevice(f.origin); err == nil {
		t.Fatal("a device was stored without an approval")
	}
}

func TestLoginPrintsTheAddressWhenNoBrowserOpens(t *testing.T) {
	f := newFake(t, false)
	a, out, _ := testApp(t, f)
	a.loginTimeout = 300 * time.Millisecond
	a.openBrowser = func(string) error { return os.ErrNotExist }
	a.runArgs("login", f.origin)
	if !strings.Contains(out.String(), "Could not open a browser") {
		t.Fatalf("the failure to start a browser was not reported:\n%s", out)
	}
	if n := strings.Count(out.String(), f.origin+"/ssh/login?"); n != 1 {
		t.Fatalf("the sign-in address was printed %d times, want once:\n%s", n, out)
	}
}

// A browser opener that starts fine proves nothing: xdg-open exits 0 in a headless shell and
// shows nothing. The address must be printed anyway, with where it has to be opened.
func TestLoginPrintsTheAddressWhenTheOpenerSucceeds(t *testing.T) {
	f := newFake(t, false)
	a, out, _ := testApp(t, f)
	a.loginTimeout = 300 * time.Millisecond
	var page string
	a.openBrowser = func(p string) error { page = p; return nil }
	a.runArgs("login", f.origin)
	if page == "" {
		t.Fatal("the opener was not called")
	}
	if n := strings.Count(out.String(), page); n != 1 {
		t.Fatalf("the address passed to the opener was printed %d times, want once:\n%s", n, out)
	}
	u, err := url.Parse(page)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := url.Parse(u.Query().Get("callback"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ON THIS COMPUTER", "127.0.0.1:" + cb.Port()} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out.String(), "Could not open") {
		t.Errorf("a started opener was reported as a failure:\n%s", out)
	}
	// The address comes after the "Opening" line and before the wait.
	o := out.String()
	i, j, k := strings.Index(o, "Opening your browser"), strings.Index(o, page), strings.Index(o, "Waiting for approval...")
	if i < 0 || j < i || k < j {
		t.Errorf("order is wrong (opening %d, address %d, waiting %d):\n%s", i, j, k, o)
	}
}

// loginHintOutput runs login against a fake that never answers (the wait ends at the short
// timeout) with the given environment, and returns what was printed and the callback port.
func loginHintOutput(t *testing.T, env map[string]string) (out, port string) {
	t.Helper()
	f := newFake(t, false)
	a, buf, _ := testApp(t, f)
	a.getenv = func(k string) string { return env[k] }
	a.loginTimeout = 300 * time.Millisecond
	a.openBrowser = func(p string) error {
		u, err := url.Parse(p)
		if err != nil {
			t.Fatal(err)
		}
		cb, err := url.Parse(u.Query().Get("callback"))
		if err != nil {
			t.Fatal(err)
		}
		port = cb.Port()
		return nil
	}
	a.runArgs("login", f.origin)
	if port == "" {
		t.Fatal("the opener was not called")
	}
	return buf.String(), port
}

// In a remote shell the browser's "Unable to connect" gives no hint of why, so login says it
// before the member presses Allow, with the tunnel command for the port it really listens on.
func TestLoginInARemoteShellPrintsTheTunnelCommand(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"SSH_CONNECTION": {"SSH_CONNECTION": "192.0.2.1 50000 192.0.2.2 22"},
		"SSH_TTY":        {"SSH_TTY": "/dev/pts/3"},
	} {
		t.Run(name, func(t *testing.T) {
			out, port := loginHintOutput(t, env)
			tunnel := "ssh -L 127.0.0.1:" + port + ":127.0.0.1:" + port + " <user>@<this host>"
			if !strings.Contains(out, "\n\n  "+tunnel+"\n\n") {
				t.Errorf("the tunnel command is not alone on its line:\n%s", out)
			}
			for _, want := range []string{"This looks like a remote shell", "127.0.0.1:" + port + " on THIS machine", "keeping the 127.0.0.1: in front", "never add -g", "end that tunnel", "nobody else logs in to this machine", "only if you just ran af-ssh-helper login yourself"} {
				if !strings.Contains(oneLine(out), want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}
			// One piece of guidance: the tunnel, then the address, then the wait. The address is not
			// also offered for "this computer".
			i, j, k := strings.Index(out, tunnel), strings.Index(out, "/ssh/login?"), strings.Index(out, "Waiting for approval...")
			if i < 0 || j < i || k < j {
				t.Errorf("order is wrong (tunnel %d, address %d, waiting %d):\n%s", i, j, k, out)
			}
			for _, banned := range []string{"ON THIS COMPUTER", "If no page appears"} {
				if strings.Contains(out, banned) {
					t.Errorf("output also says %q, which a remote shell contradicts:\n%s", banned, out)
				}
			}
		})
	}
}

// Neither variable set, or both empty: no hint, so a local login prints what it always did.
func TestLoginOutsideARemoteShellPrintsNoTunnelHint(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"unset": {},
		"empty": {"SSH_CONNECTION": "", "SSH_TTY": ""},
	} {
		t.Run(name, func(t *testing.T) {
			out, _ := loginHintOutput(t, env)
			for _, banned := range []string{"ssh -L", "This looks like a remote shell", "<this host>"} {
				if strings.Contains(out, banned) {
					t.Errorf("output has %q outside a remote shell:\n%s", banned, out)
				}
			}
			if !strings.Contains(out, "ON THIS COMPUTER") || !strings.Contains(out, "approval comes back to 127.0.0.1:") {
				t.Errorf("where to open the address is gone:\n%s", out)
			}
		})
	}
}

// A normal run prints the address once and still ends signed in with the same lines as before.
func TestLoginPrintsTheAddressOnceInANormalRun(t *testing.T) {
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	if rc := a.runArgs("login", f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if n := strings.Count(out.String(), f.origin+"/ssh/login?"); n != 1 {
		t.Fatalf("the sign-in address was printed %d times, want once:\n%s", n, out)
	}
	if !strings.Contains(out.String(), "OK  Signed in\n  Device: ") {
		t.Fatalf("no sign-in line:\n%s", out)
	}
}

func TestLoginRefusesWhenAlreadySignedIn(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	loginOK(t, a, f)
	before := snapshot(t, a.store.root)
	if rc := a.runArgs("login", f.origin); rc == 0 || !strings.Contains(errOut.String(), "already signed in") {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	if len(snapshot(t, a.store.root)) != len(before) {
		t.Fatal("a second login changed the stored files")
	}
}

func TestLoginRejectsAServerThatRegistersAnotherKey(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	// A man in the middle that rewrites the fingerprint.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"device_id": "dev_x", "name": "n", "fingerprint": "SHA256:other"})
	}))
	t.Cleanup(proxy.Close)
	a.openBrowser = func(page string) error {
		u, _ := url.Parse(page)
		cb := u.Query().Get("callback")
		resp, err := http.Get(cb + "?code=afssh_code_x&state=" + u.Query().Get("state"))
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if rc := a.runArgs("login", proxy.URL); rc == 0 || !strings.Contains(errOut.String(), "different key") {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	_ = f
}

// A device id ends up in a header and a file name: anything but a plain token is refused, so a
// hostile or broken server cannot inject a header line.
func TestLoginRefusesAnUnsafeDeviceID(t *testing.T) {
	for _, id := range []string{"", "a b", "x\r\nHost: evil", "../../etc", strings.Repeat("a", 65)} {
		a, _, errOut := testApp(t, nil)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req map[string]string
			_ = json.NewDecoder(r.Body).Decode(&req)
			pub, _ := parseTestPubkey(req["public_key"])
			writeJSON(w, 200, map[string]string{"device_id": id, "name": "n", "fingerprint": fingerprintOf(sshKeyBlobTest(pub))})
		}))
		a.openBrowser = func(page string) error {
			u, _ := url.Parse(page)
			resp, err := http.Get(u.Query().Get("callback") + "?code=afssh_code_x&state=" + u.Query().Get("state"))
			if err == nil {
				resp.Body.Close()
			}
			return err
		}
		rc := a.runArgs("login", srv.URL)
		srv.Close()
		if rc == 0 {
			t.Errorf("device id %q accepted", id)
		}
		if _, err := a.store.loadDevice(srv.URL); err == nil {
			t.Errorf("device id %q was stored", id)
		}
		_ = errOut
	}
}

func TestAKeyThatIsNotTheRegisteredOneIsNotUsed(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	d.Fingerprint = "SHA256:someoneelse"
	if _, err := a.store.loadKey(d); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("err = %v", err)
	}
}
