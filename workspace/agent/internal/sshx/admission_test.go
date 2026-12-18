package sshx

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/sys/unix"
)

func refused(t *testing.T, ts *httptest.Server, h http.Header, want int) {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http"), h)
	if err == nil {
		_ = conn.Close()
		t.Fatal("the stream was admitted")
	}
	if resp == nil || resp.StatusCode != want {
		t.Fatalf("want %d, got err=%v resp=%v", want, err, resp)
	}
}

func TestAdmissionRefuses(t *testing.T) {
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	with := func(change func(*streamClaims)) http.Header {
		cl := cp.claims()
		change(&cl)
		h := http.Header{}
		h.Set(StreamHeader, cp.sign(streamSignPrefix, cl))
		return h
	}
	// The unchanged claims are admitted, so each refusal below is due to its one change.
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http"), with(func(*streamClaims) {}))
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	eventually(t, "the stream to close", func() bool { return s.Active() == 0 })

	for name, change := range map[string]func(*streamClaims){
		"another path":        func(c *streamClaims) { c.Path = "/ws/pty" },
		"another method":      func(c *streamClaims) { c.Method = http.MethodPost },
		"another workspace":   func(c *streamClaims) { c.Workspace = "ws-2" },
		"another member":      func(c *streamClaims) { c.Membership = "mb-2" },
		"earlier incarnation": func(c *streamClaims) { c.Incarnation = "inc-0" },
		"earlier boot":        func(c *streamClaims) { c.BootID = "0000" },
		"no device":           func(c *streamClaims) { c.Device = "" },
		"no stream":           func(c *streamClaims) { c.Stream = "" },
		"short nonce":         func(c *streamClaims) { c.Nonce = "abc" },
		"expired":             func(c *streamClaims) { c.Expires = time.Now().Unix() - 1 },
		"valid too long":      func(c *streamClaims) { c.Expires = time.Now().Add(time.Hour).Unix() },
		"key with options":    func(c *streamClaims) { c.Key = `command="true" ` + c.Key },
		"two keys":            func(c *streamClaims) { c.Key += "\n" + testDeviceKey() },
		"not ed25519":         func(c *streamClaims) { c.Key = "ssh-rsa AAAAB3NzaC1yc2E=" },
	} {
		t.Run(name, func(t *testing.T) { refused(t, ts, with(change), http.StatusForbidden) })
	}
	t.Run("another key id", func(t *testing.T) {
		h := cp.header()
		h.Set(StreamHeader, "k9"+strings.TrimPrefix(h.Get(StreamHeader), "k1"))
		refused(t, ts, h, http.StatusForbidden)
	})
	t.Run("a query string", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/?x=1", nil)
		req.Header = cp.header()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	})
	t.Run("no signature", func(t *testing.T) { refused(t, ts, nil, http.StatusForbidden) })
	t.Run("a member mark's prefix", func(t *testing.T) {
		h := http.Header{}
		h.Set(StreamHeader, cp.sign("af-member-origin/v1\n", cp.claims()))
		refused(t, ts, h, http.StatusForbidden)
	})
	t.Run("another signer", func(t *testing.T) {
		h := cp.header()
		parts := strings.Split(h.Get(StreamHeader), ".")
		other := newTestCP(t).sign(streamSignPrefix, cp.claims())
		h.Set(StreamHeader, parts[0]+"."+parts[1]+"."+strings.Split(other, ".")[2])
		refused(t, ts, h, http.StatusForbidden)
	})
}

func TestAStreamSignatureWorksOnce(t *testing.T) {
	_, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	h := cp.header()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http"), h)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	refused(t, ts, h, http.StatusForbidden)
}

func TestWithoutAnIncarnationNothingIsAdmitted(t *testing.T) {
	_, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	t.Setenv(EnvIncarnation, "")
	refused(t, ts, cp.header(), http.StatusServiceUnavailable)
}

func TestEachConnectionAcceptsOnlyItsOwnKey(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ssh")
	// $5 is the AuthorizedKeysFile option; print the file it names.
	s, ts, cp := newServer(t, Config{Enabled: true, StateDir: dir, SSHD: fakeSSHD(t, `cat "${5#AuthorizedKeysFile=}"; exec cat`)})
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, got, err := conn.ReadMessage()
	if err != nil || string(got) != cp.device+"\n" {
		t.Fatalf("key file = %q, %v; want the one signed key", got, err)
	}
	_ = conn.Close()
	eventually(t, "the key file to be removed", func() bool {
		left, _ := os.ReadDir(filepath.Join(dir, connDirName))
		return s.Active() == 0 && len(left) == 0
	})
}

// A peer that stops answering is cut off even while the relay is stuck writing to sshd, where no
// read deadline fires.
func TestSilentPeerIsCutOffWhileSSHDDoesNotRead(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "echo $$ > "+pidFile+"\nexec sleep 300")})
	s.pingEvery, s.pongWait = 50*time.Millisecond, 600*time.Millisecond
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	// Far more than a pipe holds; never reading means no pong either.
	chunk := make([]byte, 64<<10)
	for i := 0; i < 8; i++ {
		if err := conn.WriteMessage(websocket.BinaryMessage, chunk); err != nil {
			break
		}
	}
	eventually(t, "the silent stream to close", func() bool { return s.Active() == 0 })
	b, _ := os.ReadFile(pidFile)
	if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid <= 0 {
		t.Fatalf("sshd never started: %q", b)
	}
}

func TestAnsweringPeerStaysConnected(t *testing.T) {
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	s.pingEvery, s.pongWait = 50*time.Millisecond, 600*time.Millisecond
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	// Reading is what answers pings.
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	time.Sleep(1500 * time.Millisecond)
	if s.Active() != 1 {
		t.Fatal("a peer that answers pings was cut off")
	}
}

func TestIdentity(t *testing.T) {
	_, _, _ = newServer(t, Config{Enabled: true})
	s := New(Config{Enabled: true, SSHKeygen: keygenPath(t), StateDir: filepath.Join(t.TempDir(), "ssh")})
	w := httptest.NewRecorder()
	s.HandleIdentity(w, httptest.NewRequest(http.MethodGet, "/ssh/identity", nil))
	var got identity
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got.BootID != bootID || len(got.BootID) != 32 || !validDeviceKey(got.HostKey) {
		t.Fatalf("identity = %+v", got)
	}

	off := New(Config{StateDir: filepath.Join(t.TempDir(), "ssh")})
	w = httptest.NewRecorder()
	off.HandleIdentity(w, httptest.NewRequest(http.MethodGet, "/ssh/identity", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled identity answered %d", w.Code)
	}
}

func TestAnExpiredNonceIsNotRecorded(t *testing.T) {
	var c nonceCache
	if err := c.record("n", time.Now().Unix()-1); err != errExpired {
		t.Fatalf("record = %v, want errExpired", err)
	}
}

// Refusals after admission allocate per connection, and have to give all of it back.
func TestRefusedUpgradesLeaveNothingBehind(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ssh")
	s, ts, cp := newServer(t, Config{Enabled: true, StateDir: dir, SSHD: fakeSSHD(t, "exec cat")})
	// A plain GET with a good signature gets as far as the upgrade and fails there.
	get := func() {
		req, _ := http.NewRequest(http.MethodGet, ts.URL, nil)
		req.Header = cp.header()
		req.Close = true
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status = %d, want the upgrader's 400", resp.StatusCode)
		}
	}
	get()
	fds := func() int {
		list, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skip("no /proc")
		}
		return len(list)
	}
	eventually(t, "the first request to finish", func() bool { return s.Active() == 0 })
	before := fds()
	for range 30 {
		get()
	}
	eventually(t, "the descriptors to be closed", func() bool { return fds() <= before+5 })
	if left, _ := os.ReadDir(filepath.Join(dir, connDirName)); len(left) != 0 {
		t.Fatalf("%d key files left", len(left))
	}
}

// A process that left sshd's group keeps its stdout and stderr open. The stream still ends, with
// everything sshd wrote.
func TestSSHDExitWithItsPipesHeldOpen(t *testing.T) {
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "setsid sleep 9 </dev/null &\nhead -c 4000000 /dev/zero")})
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(6 * time.Second))
	total := 0
	for {
		_, b, err := conn.ReadMessage()
		if err != nil {
			if !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				t.Fatalf("want a normal close, got %v", err)
			}
			break
		}
		total += len(b)
	}
	if total != 4000000 {
		t.Fatalf("received %d bytes, want 4000000", total)
	}
	eventually(t, "the stream to be forgotten", func() bool { return s.Active() == 0 })
}

// The group is signalled only when waitid vouches for its id. A second process in sshd's group
// tells that apart from signalling sshd alone.
func TestEndingAStreamSweepsTheGroupOnlyWithWaitid(t *testing.T) {
	for name, waitidErr := range map[string]error{"waitid works": nil, "waitid refused": syscall.ENOSYS} {
		t.Run(name, func(t *testing.T) {
			if waitidErr != nil {
				old := waitExited
				waitExited = func(int) error { return waitidErr }
				t.Cleanup(func() { waitExited = old })
			}
			if fd, err := unix.PidfdOpen(os.Getpid(), 0); err != nil {
				t.Skipf("no pidfd here: %v", err)
			} else {
				_ = unix.Close(fd)
			}
			dir := t.TempDir()
			script := "sleep 9 </dev/null >/dev/null 2>&1 &\necho $! > " + dir + "/member\necho $$ > " + dir + "/leader\nexec cat"
			s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, script)})
			conn, _, err := dial(t, ts, cp)
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.WriteMessage(websocket.BinaryMessage, []byte("still here")); err != nil {
				t.Fatal(err)
			}
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, got, err := conn.ReadMessage(); err != nil || string(got) != "still here" {
				t.Fatalf("got %q, %v: sshd was killed while running", got, err)
			}
			pid := func(file string) int {
				b, _ := os.ReadFile(filepath.Join(dir, file))
				n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
				if n <= 0 {
					t.Fatalf("no pid in %s: %q", file, b)
				}
				return n
			}
			leader, member := pid("leader"), pid("member")
			// A handle, not the number: by cleanup time the number may name another process.
			handle, err := unix.PidfdOpen(member, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = unix.PidfdSendSignal(handle, syscall.SIGKILL, nil, 0)
				_ = unix.Close(handle)
			})
			// A killed orphan may linger as a zombie until init reaps it.
			alive := func(n int) bool {
				b, err := os.ReadFile("/proc/" + strconv.Itoa(n) + "/stat")
				return err == nil && !strings.Contains(string(b), ") Z ")
			}
			_ = conn.Close()
			eventually(t, "the stream to be forgotten", func() bool { return s.Active() == 0 })
			if alive(leader) {
				t.Fatal("sshd survived")
			}
			if waitidErr == nil {
				eventually(t, "the group member to die", func() bool { return !alive(member) })
			} else if !alive(member) {
				t.Fatal("the group was signalled without waitid vouching for it")
			}
		})
	}
}

// Where waitid is refused an sshd could not be reaped, so none is started.
func TestWithoutWaitidNoSSHDIsStarted(t *testing.T) {
	old := waitidUsable
	waitidUsable = func() bool { return false }
	t.Cleanup(func() { waitidUsable = old })
	_, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	refused(t, ts, cp.header(), http.StatusServiceUnavailable)
}

func TestNonceCacheFullRefusesAndKeepsNoncesPastTheirSkew(t *testing.T) {
	var c nonceCache
	exp := time.Now().Unix() + 20
	for i := 0; i < nonceCap; i++ {
		if err := c.record("n"+strconv.Itoa(i), exp); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.record("one-more", exp); err != errCacheFull {
		t.Fatalf("a full cache answered %v, want errCacheFull", err)
	}
	// Expired by a few seconds is not forgotten: the host's clock may have been stepped back.
	c.mu.Lock()
	for n := range c.seen {
		c.seen[n] = time.Now().Unix() - 5
	}
	c.mu.Unlock()
	if err := c.record("again", exp); err != errCacheFull {
		t.Fatalf("a nonce within its skew was dropped: %v", err)
	}
	c.mu.Lock()
	for n := range c.seen {
		c.seen[n] = time.Now().Unix() - int64(clockSkew/time.Second) - 1
	}
	c.mu.Unlock()
	if err := c.record("again", exp); err != nil {
		t.Fatalf("nonces past their skew were not dropped: %v", err)
	}
}

func TestAPartialHostKeyIsRepaired(t *testing.T) {
	for name, damage := range map[string]func(dir string){
		"empty private key": func(dir string) { _ = os.WriteFile(filepath.Join(dir, hostKeyName), nil, 0o600) },
		"no public key":     func(dir string) { _ = os.Remove(filepath.Join(dir, hostKeyName+".pub")) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "ssh")
			s := New(Config{Enabled: true, SSHKeygen: keygenPath(t), StateDir: dir})
			first, err := s.hostPublicKey()
			if err != nil {
				t.Fatal(err)
			}
			damage(dir)
			again := New(Config{Enabled: true, SSHKeygen: keygenPath(t), StateDir: dir})
			got, err := again.hostPublicKey()
			if err != nil {
				t.Fatalf("a damaged key pair was not repaired: %v", err)
			}
			if name == "no public key" && got != first {
				t.Fatal("the public half was derived from another key")
			}
		})
	}
}

func TestPathsThatCannotGoIntoSSHDConfigAreRefused(t *testing.T) {
	for _, bad := range []string{"has space", "per%cent", "quo\"te", "line\nbreak"} {
		s := New(Config{Enabled: true, SSHKeygen: keygenPath(t), StateDir: filepath.Join(t.TempDir(), bad)})
		if err := s.setup(); err == nil {
			t.Errorf("a state directory named %q was accepted", bad)
		}
	}
}

// The header the Control Plane signs (control-plane/ssh_relay_support_test.go writes the file)
// verifies here, with every claim in the place this side reads it from. A claim renamed on one
// side only fails this test or the Control Plane's, not a connection at some customer's.
func TestTheControlPlanesFixtureHeaderVerifies(t *testing.T) {
	raw, err := os.ReadFile("../../../../scripts/fixtures/ssh-stream-header.json")
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Keys               string       `json:"keys"`
		Header             string       `json:"header"`
		Claims             streamClaims `json:"claims"`
		TTLSeconds         int          `json:"ttlSeconds"`
		WrongPurposeHeader string       `json:"wrongPurposeHeader"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	keys := map[string]ed25519.PublicKey{}
	for _, item := range strings.Split(fx.Keys, ",") {
		kid, enc, ok := strings.Cut(item, ":")
		pub, err := base64.RawURLEncoding.DecodeString(enc)
		if !ok || err != nil || len(pub) != ed25519.PublicKeySize {
			t.Fatalf("key %q: %v", item, err)
		}
		keys[kid] = ed25519.PublicKey(pub)
	}
	got, err := verifyStreamSignature(fx.Header, keys)
	if err != nil {
		t.Fatalf("the Control Plane's header does not verify: %v", err)
	}
	if got != fx.Claims {
		t.Errorf("claims read as %+v, signed as %+v", got, fx.Claims)
	}
	// Every field is set in the fixture, so a claim the Agent does not read at all shows here.
	if got.Method == "" || got.Path == "" || got.Key == "" || got.Workspace == "" || got.Membership == "" || got.Device == "" ||
		got.Incarnation == "" || got.BootID == "" || got.Stream == "" || got.Expires == 0 || got.Nonce == "" {
		t.Errorf("the fixture leaves a claim empty: %+v", got)
	}
	// The same claims signed with the same key under another purpose's prefix do not verify.
	if fx.WrongPurposeHeader == "" {
		t.Fatal("the fixture has no header signed for another purpose")
	}
	if _, err := verifyStreamSignature(fx.WrongPurposeHeader, keys); err == nil {
		t.Error("a header signed under the member-origin prefix verified as a stream signature")
	}
	// How long the Control Plane signs for is no longer than the Agent accepts.
	if ttl := time.Duration(fx.TTLSeconds) * time.Second; ttl <= 0 || ttl > maxStreamLifetime {
		t.Errorf("the Control Plane signs for %s, the Agent accepts up to %s", ttl, maxStreamLifetime)
	}
}

// When the Agent is told to stop, admission closes by its own hand: the open streams end, a new
// one and the identity both answer 503, whichever way the Control Plane stops the Workspace.
func TestDrainClosesAdmissionAndOpenStreams(t *testing.T) {
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the stream to open", func() bool { return s.Active() == 1 })
	s.Drain()
	eventually(t, "the open stream to end", func() bool { return s.Active() == 0 })
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Error("a drained stream still delivers data")
	}
	refused(t, ts, cp.header(), http.StatusServiceUnavailable)
	w := httptest.NewRecorder()
	s.HandleIdentity(w, httptest.NewRequest(http.MethodGet, "/ssh/identity", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("identity while draining: %d, want 503", w.Code)
	}
}

func TestIdentityReportsTheStartsIncarnation(t *testing.T) {
	t.Setenv(EnvIncarnation, "inc-7")
	s := New(Config{Enabled: true, SSHKeygen: keygenPath(t), StateDir: filepath.Join(t.TempDir(), "ssh")})
	w := httptest.NewRecorder()
	s.HandleIdentity(w, httptest.NewRequest(http.MethodGet, "/ssh/identity", nil))
	var got identity
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Incarnation != "inc-7" {
		t.Fatalf("%d %s: %v", w.Code, w.Body, err)
	}
}

// Drain between a stream's signature check and its registration: the stream finds it set, and is
// refused, instead of registering after the list of streams to close was taken.
func TestDrainBetweenAdmissionAndRegistrationRefusesTheStream(t *testing.T) {
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	reached := false
	s.testAfterAdmit = func() { reached = true; s.Drain() }
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http"), cp.header())
	if err == nil {
		_ = conn.Close()
		t.Fatal("the stream was admitted after a drain")
	}
	body := ""
	if resp != nil {
		b, _ := io.ReadAll(resp.Body)
		body = string(b)
	}
	if !reached || resp == nil || resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "ssh_draining") {
		t.Fatalf("hook reached=%v, answer %v %q: want the drain's own 503", reached, resp, body)
	}
	if s.Active() != 0 {
		t.Errorf("%d streams are registered after the drain", s.Active())
	}
}

// The identity request that was in the middle of reading the key when the Agent was told to stop
// does not answer as if it were the current Agent.
func TestDrainDuringTheIdentityRequestRefusesIt(t *testing.T) {
	s := New(Config{Enabled: true, SSHKeygen: keygenPath(t), StateDir: filepath.Join(t.TempDir(), "ssh")})
	reached := false
	s.testAfterKey = func() { reached = true; s.Drain() }
	w := httptest.NewRecorder()
	s.HandleIdentity(w, httptest.NewRequest(http.MethodGet, "/ssh/identity", nil))
	if !reached || w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "ssh_draining") {
		t.Errorf("hook reached=%v, identity answered %d after a drain in the middle of it, want the drain's 503: %s", reached, w.Code, w.Body)
	}
}
