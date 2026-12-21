package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestParseAWSExecArgs(t *testing.T) {
	o, list := parseAWSExecArgs([]string{"--profile=prod", "--account", "123456789012", "--keep-aws-config",
		"--region", "eu-west-1", "-q", "--no-login", "--", "cdk", "deploy", "--profile", "other"})
	if list || o.Profile != "prod" || o.Account != "123456789012" || !o.KeepConfig || o.Region != "eu-west-1" ||
		!o.Quiet || o.Login != "never" || strings.Join(o.Argv, " ") != "cdk deploy --profile other" {
		t.Fatalf("parsed %+v list=%v", o, list)
	}
	if o, list := parseAWSExecArgs([]string{"--list"}); !list || o.Login != "auto" {
		t.Fatalf("--list: %+v %v", o, list)
	}
}

// ADR 0102 decision 5: a measured kind gets its own wait; an unmeasured kind or an unknown
// caller gets the short wait that no tool's timeout plausibly cuts.
func TestConsoleLoginWaitByKind(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	session.WriteMeta(session.Meta{Name: "c1", Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "x1", Kind: session.KindCodex})
	session.WriteMeta(session.Meta{Name: "s1", Kind: session.KindShell})
	for name, want := range map[string]time.Duration{
		"c1": 90 * time.Second, "x1": 90 * time.Second,
		"s1":     consoleLoginUnmeasuredWait,
		"nosuch": consoleLoginUnmeasuredWait, "": consoleLoginUnmeasuredWait,
	} {
		if got := consoleLoginWait(name); got != want {
			t.Errorf("%q: wait = %s, want %s", name, got, want)
		}
	}
	// docs/log/120 §1.1: every measured kind either outlasts 90 s or keeps the output.
	for _, k := range []string{session.KindClaude, session.KindCodex, session.KindOpencode,
		session.KindCopilot, session.KindCursor, session.KindKiro, session.KindMuse, session.KindAgy, session.KindLcpp} {
		if consoleLoginWaits[k] != 90*time.Second {
			t.Errorf("%s: measured wait = %s, changed without a new measurement", k, consoleLoginWaits[k])
		}
	}
}

// A terminal that is not an agent's (Shell or SSM pane, a login with no session) asks the
// Console and waits the long time; an agent's run keeps its per-kind wait and, even with a
// pty, its own path.
func TestConsoleLoginWaitForATerminal(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	session.WriteMeta(session.Meta{Name: "c1", Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "s1", Kind: session.KindShell})
	session.WriteMeta(session.Meta{Name: "m1", Kind: session.KindSSM})
	for _, tc := range []struct {
		name        string
		interactive bool
		wait        time.Duration
		terminal    bool
	}{
		{"s1", true, consoleLoginTerminalWait, true},
		{"m1", true, consoleLoginTerminalWait, true},
		{"", true, consoleLoginTerminalWait, true},
		{"nosuch", true, consoleLoginTerminalWait, true},
		{"c1", true, 90 * time.Second, false},
		{"c1", false, 90 * time.Second, false},
		{"s1", false, consoleLoginUnmeasuredWait, false},
		{"", false, consoleLoginUnmeasuredWait, false},
	} {
		wait, terminal := consoleLoginWaitFor(tc.name, tc.interactive)
		if wait != tc.wait || terminal != tc.terminal {
			t.Errorf("%q interactive=%v: (%s, %v), want (%s, %v)", tc.name, tc.interactive, wait, terminal, tc.wait, tc.terminal)
		}
	}
	if consoleLoginTerminalWait != 10*time.Minute {
		t.Errorf("terminal wait = %s", consoleLoginTerminalWait)
	}
}

// Issue #6774: at a terminal that reached the Workspace over sshd the member is not at the
// Console, so the default login is the device-code login in that terminal. The rows are
// who is running (a Shell pane or a login with no session, an agent), whether it has a
// terminal, whether the environment shows an sshd login, and which flag was given.
func TestAWSLoginRouteMatrix(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	session.WriteMeta(session.Meta{Name: "c1", Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "s1", Kind: session.KindShell})
	sshEnv := []string{"PATH=/bin", "SSH_CONNECTION=UNKNOWN 65535 UNKNOWN 65535", "SSH_TTY=/dev/pts/5"}
	sshNoTTYEnv := []string{"PATH=/bin", "SSH_CONNECTION=UNKNOWN 65535 UNKNOWN 65535", "SSH_CLIENT=UNKNOWN 65535 65535"}
	plainEnv := []string{"PATH=/bin", "TERM=xterm-256color"}
	for _, tc := range []struct {
		name        string
		session     string
		interactive bool
		env         []string
		login       string
		terminal    bool // ask the Console from a terminal (the old default)
		ssh         bool // log in here because the terminal is an SSH one
		wait        time.Duration
	}{
		// A member's terminal.
		{"ssh, tty, default", "", true, sshEnv, "auto", false, true, consoleLoginTerminalWait},
		{"ssh, tty, default, in a Shell pane", "s1", true, sshEnv, "auto", false, true, consoleLoginTerminalWait},
		{"ssh, tty, --login", "", true, sshEnv, "always", false, false, consoleLoginTerminalWait},
		{"ssh, tty, --no-login", "", true, sshEnv, "never", false, false, consoleLoginTerminalWait},
		{"not ssh, tty, default", "", true, plainEnv, "auto", true, false, consoleLoginTerminalWait},
		{"not ssh, tty, --login", "", true, plainEnv, "always", true, false, consoleLoginTerminalWait},
		// No terminal: plain `ssh host cmd`, a script, an agent's tool call. The Console request stays.
		{"ssh, no tty, default", "", false, sshNoTTYEnv, "auto", false, false, consoleLoginUnmeasuredWait},
		{"ssh, no tty, in a Shell pane", "s1", false, sshNoTTYEnv, "auto", false, false, consoleLoginUnmeasuredWait},
		{"not ssh, no tty", "", false, plainEnv, "auto", false, false, consoleLoginUnmeasuredWait},
		// An agent's session keeps its own path, with or without the sshd variables.
		{"agent, no tty", "c1", false, plainEnv, "auto", false, false, 90 * time.Second},
		{"agent, no tty, ssh env", "c1", false, sshNoTTYEnv, "auto", false, false, 90 * time.Second},
		{"agent, tty, ssh env", "c1", true, sshEnv, "auto", false, false, 90 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait, terminal, ssh := awsLoginRoute(tc.session, tc.interactive, tc.login, tc.env)
			if wait != tc.wait || terminal != tc.terminal || ssh != tc.ssh {
				t.Fatalf("(%s, terminal=%v, ssh=%v), want (%s, %v, %v)", wait, terminal, ssh, tc.wait, tc.terminal, tc.ssh)
			}
		})
	}
}
