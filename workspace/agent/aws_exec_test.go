package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/awsx"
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
	// Grok has no measured wait (it is not in consoleLoginWaits) and is still an agent.
	session.WriteMeta(session.Meta{Name: "g1", Kind: session.KindGrok})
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
		// A registered agent kind with no measured wait: a pty and SSH_* in its environment must not
		// make it a member's terminal.
		{"unmeasured agent (Grok), tty, ssh env", "g1", true, sshEnv, "auto", false, false, consoleLoginUnmeasuredWait},
		{"unmeasured agent (Grok), tty, not ssh", "g1", true, plainEnv, "auto", false, false, consoleLoginUnmeasuredWait},
		{"unmeasured agent (Grok), no tty", "g1", false, sshNoTTYEnv, "auto", false, false, consoleLoginUnmeasuredWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait, terminal, ssh := awsLoginRoute(tc.session, tc.interactive, tc.login, tc.env)
			if wait != tc.wait || terminal != tc.terminal || ssh != tc.ssh {
				t.Fatalf("(%s, terminal=%v, ssh=%v), want (%s, %v, %v)", wait, terminal, ssh, tc.wait, tc.terminal, tc.ssh)
			}
		})
	}
}

// agentKindSession is af-aws-exec's own question; agentSession (the measured-wait table) is the
// shared one af-gcloud-exec reads through consoleLoginWaitFor, and must not move with it.
func TestAgentKindSessionIsNotTheWaitTable(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	for name, kind := range map[string]string{"c1": session.KindClaude, "g1": session.KindGrok, "l1": session.KindLcpp,
		"s1": session.KindShell, "m1": session.KindSSM, "x1": "no-such-kind"} {
		session.WriteMeta(session.Meta{Name: name, Kind: kind})
	}
	for name, want := range map[string]bool{"c1": true, "g1": true, "l1": true, "s1": false, "m1": false, "x1": false, "nosuch": false, "": false} {
		if got := agentKindSession(name); got != want {
			t.Errorf("agentKindSession(%q) = %v, want %v", name, got, want)
		}
	}
	if agentSession("g1") {
		t.Error("agentSession (the shared, table-based answer) now counts Grok")
	}
}

// af-gcloud-exec reads consoleLoginWaitFor: a Grok session with a pty is still a member's
// terminal there, asks the Console and waits the long time, as before this change.
func TestGcloudRouteForAGrokTerminalIsUnchanged(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	session.WriteMeta(session.Meta{Name: "g1", Kind: session.KindGrok})
	wait, terminal := consoleLoginWaitFor("g1", true)
	if wait != consoleLoginTerminalWait || !terminal {
		t.Fatalf("consoleLoginWaitFor(Grok, pty) = (%s, %v), want (%s, true)", wait, terminal, consoleLoginTerminalWait)
	}
	if wait, terminal := consoleLoginWaitFor("g1", false); wait != consoleLoginUnmeasuredWait || terminal {
		t.Fatalf("consoleLoginWaitFor(Grok, no pty) = (%s, %v)", wait, terminal)
	}
}

// OSC 8 links are for a terminal that came in over sshd and says what it is, and can be switched
// off.
func TestAWSHyperlinks(t *testing.T) {
	ssh := []string{"SSH_CONNECTION=UNKNOWN 65535 UNKNOWN 65535", "TERM=xterm-256color"}
	for name, tc := range map[string]struct {
		interactive bool
		env         []string
		want        bool
	}{
		"ssh terminal":       {true, ssh, true},
		"ssh, no tty":        {false, ssh, false},
		"console terminal":   {true, []string{"TERM=xterm-256color"}, false},
		"ssh, TERM linux":    {true, []string{"SSH_TTY=/dev/pts/1", "TERM=linux"}, false},
		"ssh, TERM screen":   {true, []string{"SSH_TTY=/dev/pts/1", "TERM=screen-256color"}, false},
		"ssh, opted out":     {true, append([]string{noHyperlinksEnv + "=1"}, ssh...), false},
		"ssh, empty opt-out": {true, append([]string{noHyperlinksEnv + "="}, ssh...), true},
	} {
		if got := awsHyperlinks(tc.interactive, tc.env); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestConsoleReachable(t *testing.T) {
	other := errors.New("could not reach the CP")
	for name, tc := range map[string]struct {
		base     string
		viaAgent bool
		err      error
		want     bool
	}{
		"CP address in the environment":                {"https://af.example.com", false, awsx.ErrBridgeOff, true},
		"no address, the Agent has a bridge":           {"", true, nil, true},
		"no address, the Agent could not reach the CP": {"", true, other, true},
		"no address, the Agent has no bridge":          {"", true, awsx.ErrBridgeOff, false},
		"no address, no Agent":                         {"", false, awsx.ErrBridgeOff, false},
	} {
		if got := consoleReachable(tc.base, tc.viaAgent, tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
