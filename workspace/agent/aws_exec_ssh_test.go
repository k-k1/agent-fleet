package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/creack/pty"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
)

// Issue #6774, through the real entry point (TestMain re-runs this binary as af-aws-exec).
//
// What the Workspace's sshd gives a login (measured with `sshd -i` and the generated config):
// HOME, PATH, SHELL, USER, LOGNAME, TERM and SSH_CONNECTION / SSH_CLIENT, plus SSH_TTY with a
// terminal. None of the Agent's variables: no CP address, no bridge token, no session name.

const fakeAWSForSSH = `#!/bin/sh
case "$1 $2" in
"configure export-credentials")
  [ -f "$HOME/loggedIn" ] || { echo "Error loading SSO Token: Token for af-prod does not exist" >&2; exit 255; }
  echo '{"Version":1,"AccessKeyId":"ASIAFAKE","SecretAccessKey":"sekret","SessionToken":"tok","Expiration":"2030-01-01T00:00:00+00:00"}'
  exit 0 ;;
"ssm start-session")
  echo "$* region=$AWS_REGION key=$AWS_ACCESS_KEY_ID" > "$HOME/ssmArgs"; echo "SESSION-STARTED"; exit 0 ;;
"sso login")
  echo "$*" > "$HOME/loginArgs"
  printf '%s\n' 'Browser will not be automatically opened.' 'Please visit the following URL:' '' \
    'https://device.sso.ap-northeast-1.amazonaws.com/' '' 'Then enter the code:' '' 'ABCD-EFGH' '' \
    'Alternatively, you may visit the following URL which will autofill the code upon loading:' \
    'https://device.sso.ap-northeast-1.amazonaws.com/?user_code=ABCD-EFGH'
  touch "$HOME/loggedIn"; exit 0 ;;
"sts get-caller-identity")
  echo "arn:aws:sts::123456789012:assumed-role/AWSReservedSSO_Dev_0123456789abcdef/me"; exit 0 ;;
esac
exit 1
`

// sshRig is a Workspace as far as af-aws-exec can tell: an Agent (this process) that holds the
// bridge and serves it on its socket, a CP that lists one Settings profile, and a HOME.
type sshRig struct {
	home string
	// hosts is what the CP lists as the member's SSM hosts; nil leaves the key out, as an older
	// Control Plane does.
	hosts []map[string]any
	// profileAccount overrides the account Settings gives the profile ("" = the one STS reports);
	// hostsUnavailable has the CP report that it could not read the hosts.
	profileAccount   string
	hostsUnavailable bool
	// hits counts the pulls the CP answered.
	hits atomic.Int32
	cp   *httptest.Server
}

func newSSHRig(t *testing.T, serveAgent bool) *sshRig {
	t.Helper()
	rig := &sshRig{}
	// A short path: the Agent's socket lives under HOME and sockaddr_un holds 107 bytes.
	home, err := os.MkdirTemp("/tmp", "afssh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/aws-profiles" || r.Header.Get("Authorization") != "Bearer bridge-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		rig.hits.Add(1)
		w.Header().Set("X-AF-AWS-Profiles", "2")
		account := "123456789012"
		if rig.profileAccount != "" {
			account = rig.profileAccount
		}
		body := map[string]any{"profiles": []map[string]any{{
			"id": "p1", "name": "prod", "label": "prod", "startUrl": "https://example.awsapps.com/start",
			"ssoRegion": "ap-northeast-1", "accountId": account, "roleName": "Dev", "region": "us-west-2",
		}}}
		// Hosts go only to an Agent that asks for them, as the CP does.
		if r.Header.Get("X-AF-AWS-Hosts") == "1" {
			switch {
			case rig.hostsUnavailable:
				body["hostsUnavailable"] = true
			case rig.hosts != nil:
				body["hosts"] = rig.hosts
			}
		}
		json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(cp.Close)
	rig.cp = cp
	// The Agent's own environment; the wrapper child below gets none of it.
	t.Setenv("AF_CP_BASE_URL", cp.URL)
	t.Setenv("AF_AWS_PROFILES_TOKEN", "bridge-token")
	if serveAgent {
		stop, err := awsx.ServeLocalSync()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
	}
	rig.home = home
	return rig
}

// run starts af-aws-exec with an environment shaped like a Workspace SSH login: on a pty when
// withPTY, on /dev/null and pipes when not. It returns the exit code and what it printed.
func (r *sshRig) run(t *testing.T, withPTY bool, extraEnv []string, args ...string) (int, string) {
	t.Helper()
	return r.runChild(t, awsExecChildEnv, withPTY, extraEnv, args...)
}

// runChild is run for the wrapper named by childEnv (awsExecChildEnv or ssmChildEnv).
func (r *sshRig) runChild(t *testing.T, childEnv string, withPTY bool, extraEnv []string, args ...string) (int, string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "aws"), []byte(fakeAWSForSSH), 0o755); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self)
	env := []string{
		"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + r.home, "SHELL=/bin/bash", "USER=dev", "LOGNAME=dev",
		"SSH_CONNECTION=UNKNOWN 65535 UNKNOWN 65535", "SSH_CLIENT=UNKNOWN 65535 65535",
		childEnv + "=" + strings.Join(args, "\n"),
	}
	if withPTY {
		env = append(env, "SSH_TTY=/dev/pts/9")
	}
	if !hasKey(extraEnv, "TERM") {
		env = append(env, "TERM=xterm-256color")
	}
	cmd.Env = append(env, extraEnv...)

	var out bytes.Buffer
	var master *os.File
	if withPTY {
		var tty *os.File
		master, tty, err = pty.Open()
		if err != nil {
			t.Skipf("no pty here: %v", err)
		}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		defer master.Close()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		tty.Close()
		done := make(chan struct{})
		go func() { io.Copy(&out, master); close(done) }() // ends with EIO when the child is gone
		werr := cmd.Wait()
		<-done
		return exitCode(t, werr), out.String()
	}
	cmd.Stdout, cmd.Stderr = &out, &out
	werr := cmd.Run()
	return exitCode(t, werr), out.String()
}

func hasKey(env []string, key string) bool {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return true
		}
	}
	return false
}

func exitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return ee.ExitCode()
}

const (
	sshDevURL = "https://device.sso.ap-northeast-1.amazonaws.com/"
	sshWarn   = "Approve only a code you started yourself just now."
	sshWhy    = "this terminal came in over Workspace SSH, so the login runs here and the Agent Fleet Console is not asked"
)

// The acceptance case: a Workspace SSH terminal with an expired login, a Settings profile and
// no --account. The wrapper has none of the Agent's variables, learns the profile from the
// Agent, runs the device-code login in the terminal, says why, and continues after approval.
func TestAWSExecOverSSHLogsInInTheTerminal(t *testing.T) {
	rig := newSSHRig(t, true)
	code, out := rig.run(t, true, nil, "--profile", "prod", "-q", "--", "sh", "-c", "echo ran-as-$AWS_ACCESS_KEY_ID")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, want := range []string{sshWarn, sshWhy, "ABCD-EFGH", "ran-as-ASIAFAKE",
		"\x1b]8;;" + sshDevURL + "\x1b\\" + sshDevURL + "\x1b]8;;\x1b\\"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%q", want, out)
		}
	}
	if strings.Contains(out, "requested in the Agent Fleet Console") {
		t.Errorf("the Console was asked:\n%s", out)
	}
	if args, _ := os.ReadFile(filepath.Join(rig.home, "loginArgs")); !strings.Contains(string(args), "--use-device-code") {
		t.Errorf("no device-code login ran: %q", args)
	}
}

// The same terminal, with the links switched off, with a TERM that is no link terminal, and
// with the flags: nothing but the OSC 8 differs, and an explicit flag wins.
func TestAWSExecOverSSHLinksAndFlags(t *testing.T) {
	for name, tc := range map[string]struct {
		extraEnv []string
		args     []string
		code     int
		links    bool
		login    bool
	}{
		"links on":   {nil, nil, 0, true, true},
		"opted out":  {[]string{"AF_AWS_EXEC_NO_HYPERLINKS=1"}, nil, 0, false, true},
		"TERM linux": {[]string{"TERM=linux"}, nil, 0, false, true},
		"--login":    {nil, []string{"--login"}, 0, true, true},
		"--no-login": {nil, []string{"--no-login"}, 3, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newSSHRig(t, true)
			args := append(append([]string{"--profile", "prod", "-q"}, tc.args...), "--", "true")
			code, out := rig.run(t, true, tc.extraEnv, args...)
			if code != tc.code {
				t.Fatalf("exit %d, want %d:\n%s", code, tc.code, out)
			}
			if got := strings.Contains(out, "\x1b]8;;"); got != tc.links {
				t.Errorf("OSC 8 = %v, want %v:\n%q", got, tc.links, out)
			}
			if got := strings.Contains(out, "ABCD-EFGH"); got != tc.login {
				t.Errorf("device code shown = %v, want %v:\n%s", got, tc.login, out)
			}
			if !tc.login && !strings.Contains(out, "aws sso login --profile") {
				t.Errorf("--no-login did not print the login command:\n%s", out)
			}
		})
	}
}

// `ssh host cmd` has no terminal: sshd sets SSH_CONNECTION but stdin and stderr are not
// terminals, so the Console request stays, and exit 3 follows when nobody approves it.
func TestAWSExecOverSSHWithoutAPTYAsksTheConsole(t *testing.T) {
	rig := newSSHRig(t, true)
	code, out := rig.run(t, false, nil, "--profile", "prod", "-q", "--", "true")
	if code != 3 {
		t.Fatalf("exit %d, want 3:\n%s", code, out)
	}
	if !strings.Contains(out, "requested in the Agent Fleet Console") {
		t.Errorf("no Console request:\n%s", out)
	}
	if strings.Contains(out, "ABCD-EFGH") || strings.Contains(out, sshWhy) {
		t.Errorf("a login ran in a run with no terminal:\n%s", out)
	}
}

// Without an Agent to ask the wrapper has what it had before: no Settings, so the profile needs
// --account. This is the control for the cases above, which only work because the Agent answers.
func TestAWSExecOverSSHWithoutAnAgentKnowsNoSettings(t *testing.T) {
	rig := newSSHRig(t, false)
	code, out := rig.run(t, true, nil, "--profile", "prod", "-q", "--", "true")
	if code == 0 || strings.Contains(out, "ABCD-EFGH") {
		t.Fatalf("exit %d; it ran without Settings:\n%s", code, out)
	}
}
