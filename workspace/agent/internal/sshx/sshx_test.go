package sshx

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeSSHD writes a script in place of sshd. The endpoint starts it as `<script> -i -f <config>`
// and talks to it over stdin and stdout, which is all it does with the real one.
func fakeSSHD(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sshd")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func keygenPath(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	return path
}

func newServer(t *testing.T, cfg Config) (*Server, *httptest.Server, *testCP) {
	t.Helper()
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen is not installed")
	}
	if cfg.StateDir == "" {
		cfg.StateDir = filepath.Join(t.TempDir(), "ssh")
	}
	cp := newTestCP(t)
	cfg.SSHKeygen = keygenPath(t)
	s := New(cfg)
	ts := httptest.NewServer(http.HandlerFunc(s.Handle))
	t.Cleanup(ts.Close)
	return s, ts, cp
}

func dial(t *testing.T, ts *httptest.Server, cp *testCP) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http"), cp.header())
	if conn != nil {
		t.Cleanup(func() { _ = conn.Close() })
	}
	return conn, resp, err
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestDisabledAnswersNotFound(t *testing.T) {
	_, ts, cp := newServer(t, Config{Enabled: false, SSHD: fakeSSHD(t, "exec cat")})
	_, resp, err := dial(t, ts, cp)
	if err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("want a 404 refusal, got err=%v resp=%v", err, resp)
	}
}

func TestBytesFlowBothWays(t *testing.T) {
	_, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec cat")})
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteMessage(websocket.BinaryMessage, []byte("SSH-2.0-test\r\n")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, got, err := conn.ReadMessage()
	if err != nil || string(got) != "SSH-2.0-test\r\n" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestClientCloseKillsSSHD(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "echo $$ > "+pidFile+"\nexec sleep 300")})
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	eventually(t, "the sshd to start", func() bool {
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid > 0
	})
	if s.Active() != 1 {
		t.Fatalf("active = %d, want 1", s.Active())
	}
	_ = conn.Close()
	eventually(t, "the sshd to be killed", func() bool { return syscall.Kill(pid, 0) != nil })
	eventually(t, "the stream to be forgotten", func() bool { return s.Active() == 0 })
}

func TestSSHDExitClosesTheStream(t *testing.T) {
	_, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "echo bye")})
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var all string
	for {
		_, b, err := conn.ReadMessage()
		if err != nil {
			if !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
				t.Fatalf("want a normal close, got %v", err)
			}
			break
		}
		all += string(b)
	}
	if all != "bye\n" {
		t.Fatalf("output = %q", all)
	}
}

// The Agent's environment holds AGENT_TOKEN, the secret the Control Plane uses to call it. An
// external SSH session must never inherit it.
func TestSSHDDoesNotInheritTheAgentEnvironment(t *testing.T) {
	t.Setenv("AGENT_TOKEN", "do-not-leak")
	t.Setenv("AF_SECRET_PROBE", "do-not-leak")
	_, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "env")})
	conn, _, err := dial(t, ts, cp)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var all string
	for {
		_, b, err := conn.ReadMessage()
		if err != nil {
			break
		}
		all += string(b)
	}
	if !strings.Contains(all, "PATH=") {
		t.Fatalf("the probe printed no environment, so the check proves nothing: %q", all)
	}
	// Names only: a failure here must not print the values it found, which are the secrets.
	for _, line := range strings.Split(all, "\n") {
		name, _, _ := strings.Cut(line, "=")
		if name == "AGENT_TOKEN" || name == "AF_SECRET_PROBE" || strings.HasPrefix(name, "AF_") {
			t.Errorf("the Agent's environment variable %s leaked into sshd", name)
		}
	}
	if strings.Contains(all, "do-not-leak") {
		t.Error("a value from the Agent's environment leaked into sshd")
	}
}

func TestTooManyStreamsAreRefused(t *testing.T) {
	_, ts, cp := newServer(t, Config{Enabled: true, MaxStreams: 1, SSHD: fakeSSHD(t, "exec cat")})
	if _, _, err := dial(t, ts, cp); err != nil {
		t.Fatal(err)
	}
	_, resp, err := dial(t, ts, cp)
	if err == nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("want a 503 refusal, got err=%v resp=%v", err, resp)
	}
}

func TestCloseAllEndsEveryStream(t *testing.T) {
	s, ts, cp := newServer(t, Config{Enabled: true, SSHD: fakeSSHD(t, "exec sleep 300")})
	var conns []*websocket.Conn
	for i := 0; i < 2; i++ {
		c, _, err := dial(t, ts, cp)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	eventually(t, "both streams to open", func() bool { return s.Active() == 2 })
	s.CloseAll()
	eventually(t, "every stream to close", func() bool { return s.Active() == 0 })
	for _, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, _, err := c.ReadMessage(); err == nil {
			t.Fatal("a closed stream still delivered data")
		}
	}
}

func TestHostKeyIsKeptAndConfigIsRewritten(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ssh")
	_, ts, cp := newServer(t, Config{Enabled: true, StateDir: dir, SSHD: fakeSSHD(t, "exec cat")})
	if _, _, err := dial(t, ts, cp); err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(filepath.Join(dir, hostKeyName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, configName), []byte("tampered\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A key file a killed process left behind.
	stale := filepath.Join(dir, connDirName, "key-stale")
	if err := os.WriteFile(stale, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A new Server on the same directory is a restarted Agent.
	s2 := New(Config{Enabled: true, SSHKeygen: keygenPath(t), StateDir: dir, SSHD: fakeSSHD(t, "exec cat")})
	if err := s2.setup(); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(filepath.Join(dir, hostKeyName))
	if string(again) != string(key) {
		t.Fatal("the host key changed across a restart")
	}
	conf, _ := os.ReadFile(filepath.Join(dir, configName))
	if strings.Contains(string(conf), "tampered") {
		t.Fatal("sshd_config was not rewritten")
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("a stale key file survived: %v", err)
	}
	for _, perm := range []struct {
		path string
		want os.FileMode
	}{{dir, 0o700}, {filepath.Join(dir, hostKeyName), 0o600}, {filepath.Join(dir, connDirName), 0o700}} {
		info, err := os.Stat(perm.path)
		if err != nil || info.Mode().Perm() != perm.want {
			t.Fatalf("%s: mode %v, %v; want %v", perm.path, info.Mode().Perm(), err, perm.want)
		}
	}
}

// What the sshd_config allows is the measured minimum of ADR 0152; a line added or dropped here
// changes what an external client can do to the Workspace.
func TestConfigTextIsTheMeasuredMinimum(t *testing.T) {
	s := New(Config{StateDir: "/state", SFTPServer: "/usr/lib/openssh/sftp-server"})
	got := strings.Split(strings.TrimSpace(s.configText("dev")), "\n")
	set := map[string]bool{}
	for _, l := range got {
		set[l] = true
	}
	for _, want := range []string{
		"AllowUsers dev", "PasswordAuthentication no", "KbdInteractiveAuthentication no",
		"AllowTcpForwarding no", "AllowStreamLocalForwarding no",
		"AllowAgentForwarding no", "X11Forwarding no", "PermitTunnel no", "GatewayPorts no",
		"PermitUserEnvironment no", "HostKey /state/" + hostKeyName,
		"AuthorizedKeysFile none", "Subsystem sftp /usr/lib/openssh/sftp-server",
	} {
		if !set[want] {
			t.Errorf("sshd_config lacks %q", want)
		}
	}
	for _, l := range got {
		if strings.HasPrefix(l, "PermitOpen") || strings.HasPrefix(l, "ForceCommand") {
			t.Errorf("unexpected line %q", l)
		}
	}
}

// The names a login shell shows reach a session only through SetEnv, and they are text people
// set: a value must not be able to add a directive, or end the quoted argument it sits in.
func TestConfigTextHandsOnTheShellIdentity(t *testing.T) {
	setEnv := func(cfg Config) []string {
		cfg.StateDir = "/state"
		var got []string
		for _, l := range strings.Split(New(cfg).configText("dev"), "\n") {
			if strings.HasPrefix(l, "SetEnv") {
				got = append(got, l)
			}
		}
		return got
	}
	want := `SetEnv "AF_WS_TENANT=acme" "AF_WS_DEPLOYMENT=EU staging" "AF_WS_CONSOLE_URL=https://af.example.com"`
	if got := setEnv(Config{Tenant: "acme", Deployment: "EU staging", ConsoleURL: "https://af.example.com"}); len(got) != 1 || got[0] != want {
		t.Errorf("SetEnv = %q, want %q", got, want)
	}
	if got := setEnv(Config{}); len(got) != 0 {
		t.Errorf("no names, but %q", got)
	}
	got := setEnv(Config{Tenant: "a\"\nPermitRootLogin yes\n#", Deployment: `b\"c' $(id) %h`, ConsoleURL: "\x1b]0;x\x07"})
	want = `SetEnv "AF_WS_TENANT=aPermitRootLogin yes" "AF_WS_DEPLOYMENT=bc (id) h" "AF_WS_CONSOLE_URL=]0x"`
	if len(got) != 1 || got[0] != want {
		t.Errorf("hostile values: SetEnv = %q, want %q", got, want)
	}
}

// The Agent reads the names the Control Plane sends at start.
func TestConfigFromEnvReadsTheShellIdentity(t *testing.T) {
	t.Setenv("AF_WS_TENANT", "acme")
	t.Setenv("AF_WS_DEPLOYMENT", "prod")
	t.Setenv("AF_WS_CONSOLE_URL", "https://af.example.com")
	c := ConfigFromEnv()
	if c.Tenant != "acme" || c.Deployment != "prod" || c.ConsoleURL != "https://af.example.com" {
		t.Errorf("config = %+v", c)
	}
}
