package sshx

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// The tests below drive a real OpenSSH server and client through the endpoint. They run only
// when AF_TEST_REAL_SSHD names an unpacked OpenSSH root (usr/sbin/sshd, usr/lib/openssh/...):
// a fake sshd cannot show that the generated sshd_config is accepted and does what the ADR
// measured. Point TMPDIR at a directory under $HOME: with StrictModes sshd refuses an
// authorized_keys whose parent chain includes the sticky /tmp, which production never does.

const bridgeEnv = "AF_SSHX_TEST_BRIDGE_URL"

// TestBridgeProcess is not a test: ssh re-executes this binary as its ProxyCommand, and the
// process relays stdin and stdout over the WebSocket the way the Windows helper will.
func TestBridgeProcess(t *testing.T) {
	url := os.Getenv(bridgeEnv)
	if url == "" {
		t.Skip("only runs as the ProxyCommand of the real-sshd tests")
	}
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		os.Stderr.WriteString("bridge: " + err.Error() + "\n")
		os.Exit(1)
	}
	go func() {
		buf := make([]byte, 32<<10)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				if werr := conn.WriteMessage(websocket.BinaryMessage, buf[:n]); werr != nil {
					os.Exit(1)
				}
			}
			if err != nil {
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
				return
			}
		}
	}()
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			os.Exit(0)
		}
		if _, err := os.Stdout.Write(data); err != nil {
			os.Exit(1)
		}
	}
}

type realRig struct {
	ts        *httptest.Server
	srv       *Server
	dir       string
	key       string
	knownFile string
}

func newRealRig(t *testing.T) *realRig {
	t.Helper()
	root := os.Getenv("AF_TEST_REAL_SSHD")
	if root == "" {
		t.Skip("AF_TEST_REAL_SSHD is not set")
	}
	for _, tool := range []string{"ssh", "ssh-keygen", "sftp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not installed")
		}
	}
	dir := t.TempDir()
	// The unpacked sshd looks for sshd-session at its compiled-in path, so a wrapper points it
	// at the unpacked copy. A command-line option wins over the file, which is why this is safe.
	wrapper := filepath.Join(dir, "sshd")
	script := "#!/bin/sh\nexport LD_LIBRARY_PATH=" + root + "/usr/lib/x86_64-linux-gnu\nexec " + root + "/usr/sbin/sshd -o SshdSessionPath=" + root + "/usr/lib/openssh/sshd-session -o SshdAuthPath=" + root + "/usr/lib/openssh/sshd-auth \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_TEST_SECRET_TOKEN", "must-not-reach-the-session")

	s := New(Config{Enabled: true, SSHD: wrapper, SFTPServer: root + "/usr/lib/openssh/sftp-server", StateDir: filepath.Join(dir, "state"), MaxStreams: 8})
	if err := os.MkdirAll(s.cfg.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "id")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	pub, err := os.ReadFile(key + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.cfg.StateDir, keysName), pub, 0o600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(s.Handle))
	t.Cleanup(ts.Close)
	return &realRig{ts: ts, srv: s, dir: dir, key: key, knownFile: filepath.Join(dir, "known_hosts")}
}

func (r *realRig) ssh(t *testing.T, tool string, hostCheck string, key string, opts []string, args ...string) (string, error) {
	t.Helper()
	out, err := r.command(t, tool, hostCheck, key, opts, args...).CombinedOutput()
	return string(out), err
}

func (r *realRig) command(t *testing.T, tool string, hostCheck string, key string, opts []string, args ...string) *exec.Cmd {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	proxy := os.Args[0] + " -test.run=^TestBridgeProcess$"
	common := []string{
		"-F", "/dev/null", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-i", key,
		"-o", "ProxyCommand=" + proxy, "-o", "UserKnownHostsFile=" + r.knownFile,
		"-o", "StrictHostKeyChecking=" + hostCheck, "-o", "ConnectTimeout=20",
	}
	var cmd *exec.Cmd
	if tool == "sftp" {
		cmd = exec.Command("sftp", append(append(common, opts...), me.Username+"@af-test")...)
	} else {
		cmd = exec.Command("ssh", append(append(append(common, opts...), me.Username+"@af-test"), args...)...)
	}
	cmd.Env = append(os.Environ(), bridgeEnv+"=ws"+strings.TrimPrefix(r.ts.URL, "http"))
	return cmd
}

func TestRealSSHDExecAndEnvironment(t *testing.T) {
	r := newRealRig(t)
	out, err := r.ssh(t, "ssh", "accept-new", r.key, nil, "echo hello-from-session; env")
	if err != nil {
		t.Fatalf("ssh failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "hello-from-session") {
		t.Fatalf("command did not run:\n%s", out)
	}
	// Real sshd already builds the session environment itself, and rewrites its own
	// /proc/<pid>/environ, so this cannot catch an inherited environment: TestSSHDDoesNotInherit
	// TheAgentEnvironment does, against a fake sshd that prints what it was given.
	if strings.Contains(out, "AF_TEST_SECRET_TOKEN") || strings.Contains(out, "must-not-reach-the-session") {
		t.Fatal("the session saw the Agent's environment")
	}
	eventually(t, "the sshd process to be reaped", func() bool { return r.srv.Active() == 0 })
}

func TestRealSSHDHostKeyIsStableAndChecked(t *testing.T) {
	r := newRealRig(t)
	if out, err := r.ssh(t, "ssh", "accept-new", r.key, nil, "true"); err != nil {
		t.Fatalf("first connection: %v\n%s", err, out)
	}
	if out, err := r.ssh(t, "ssh", "yes", r.key, nil, "true"); err != nil {
		t.Fatalf("second connection must match the recorded host key: %v\n%s", err, out)
	}
}

func TestRealSSHDSFTP(t *testing.T) {
	r := newRealRig(t)
	batch := filepath.Join(r.dir, "batch")
	if err := os.WriteFile(batch, []byte("pwd\nls\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := r.ssh(t, "sftp", "accept-new", r.key, []string{"-b", batch})
	if err != nil {
		t.Fatalf("sftp failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Remote working directory") {
		t.Fatalf("sftp did not answer:\n%s", out)
	}
}

func TestRealSSHDRefusesAnUnknownKey(t *testing.T) {
	r := newRealRig(t)
	other := filepath.Join(r.dir, "other")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", other).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	out, err := r.ssh(t, "ssh", "accept-new", other, nil, "echo should-not-run")
	// "Permission denied" proves sshd ran and refused the key; a sshd that never started would
	// also fail the command, and that must not count as a pass.
	if err == nil || strings.Contains(out, "should-not-run") || !strings.Contains(out, "Permission denied") {
		t.Fatalf("an unregistered key was not refused by sshd:\n%s", out)
	}
}

func TestRealSSHDRefusesRemoteForwarding(t *testing.T) {
	r := newRealRig(t)
	out, err := r.ssh(t, "ssh", "accept-new", r.key, []string{"-o", "ExitOnForwardFailure=yes", "-R", "0:127.0.0.1:1"}, "true")
	if err == nil || !strings.Contains(strings.ToLower(out), "forward") {
		t.Fatalf("remote forwarding was not refused by sshd (err=%v):\n%s", err, out)
	}
}

// refuseLocalForward opens a connection through `ssh -L` and returns ssh's output. The target
// is really listening, so the only reason for it to see nothing is that sshd refused.
func refuseLocalForward(t *testing.T, network, target string) {
	t.Helper()
	r := newRealRig(t)
	remoteNet := network
	if network == "unix" {
		target = filepath.Join(r.dir, target)
	}
	backend, err := net.Listen(remoteNet, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = backend.Close() })
	var reached atomic.Bool
	go func() {
		if c, err := backend.Accept(); err == nil {
			reached.Store(true)
			_ = c.Close()
		}
	}()
	if network == "tcp" {
		target = backend.Addr().String()
	}
	local := filepath.Join(r.dir, "local.sock")
	cmd := r.command(t, "ssh", "accept-new", r.key, []string{"-N", "-L", local + ":" + target})
	var out lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	eventually(t, "ssh to open the local end of the forward", func() bool {
		c, err := net.Dial("unix", local)
		if err == nil {
			t.Cleanup(func() { _ = c.Close() })
		}
		return err == nil
	})
	eventually(t, "sshd to refuse the channel", func() bool {
		// A refused TCP channel reads "administratively prohibited", a refused socket channel only
		// "connect failed"; both are "open failed".
		return strings.Contains(out.String(), "open failed")
	})
	if reached.Load() {
		t.Fatal("the forwarded connection reached its target")
	}
}

func TestRealSSHDRefusesLocalTCPForwarding(t *testing.T) {
	refuseLocalForward(t, "tcp", "127.0.0.1:0")
}

func TestRealSSHDRefusesLocalSocketForwarding(t *testing.T) {
	refuseLocalForward(t, "unix", "backend.sock")
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
