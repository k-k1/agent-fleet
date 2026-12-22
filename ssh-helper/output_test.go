package main

import (
	"net/url"
	"strings"
	"testing"
)

// These tests pin the whole text of the main flows: a URL or a command alone on its line between
// blank lines, the result first, the next step last. They use no symbol of the layout code, so
// they can be run against a helper that does not have it.

// outputRun is one labelled sign-in with the values that differ from run to run turned into
// names.
type outputRun struct {
	t    *testing.T
	f    *fakeServer
	a    *app
	page string // the address the browser was given
}

func newOutputRun(t *testing.T) *outputRun {
	t.Helper()
	f := newFake(t, false).withTenants("team-a")
	a, _, _ := testApp(t, f)
	r := &outputRun{t: t, f: f, a: a}
	a.openBrowser = func(p string) error {
		r.page = p
		return browserApproves(t, f, p, nil)
	}
	return r
}

func (r *outputRun) names(s string) string {
	r.t.Helper()
	pairs := []string{}
	if r.page != "" {
		u, err := url.Parse(r.page)
		if err != nil {
			r.t.Fatal(err)
		}
		cb, err := url.Parse(u.Query().Get("callback"))
		if err != nil {
			r.t.Fatal(err)
		}
		key, _, err := parseHostKey(u.Query().Get("pubkey"))
		if err != nil {
			r.t.Fatal(err)
		}
		pairs = append(pairs, r.page, "<URL>", "127.0.0.1:"+cb.Port(), "127.0.0.1:<PORT>",
			":"+cb.Port()+" ", ":<PORT> ", fingerprintOfLine(key), "<KEY>")
	}
	pairs = append(pairs, fingerprintOfLine(r.f.hostKey), "<HOSTKEY>", r.f.origin, "<ORIGIN>")
	out := strings.NewReplacer(pairs...).Replace(s)
	for _, c := range out {
		if c != '\n' && (c < 0x20 || c > 0x7e) {
			r.t.Errorf("the output is not ASCII: %q in %q", c, out)
			break
		}
	}
	return out
}

func (r *outputRun) reset() { r.a.out().Reset(); r.a.errs().Reset() }

func wantOutput(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n--- got\n%s\n--- want\n%s\n--- quoted\n%q", what, got, want, got)
	}
}

const loginIntro = `Opening your browser to approve this device.
  Server: <ORIGIN>
  Key:    <KEY>

`

const loginDone = `
OK  Signed in
  Device: test-box (<KEY>)
  Tenant: team-a
  Host key pinned: <HOSTKEY>

Next: add it to OpenSSH

  af-ssh-helper config <ORIGIN> --tenant team-a --write

`

func TestOutputLogin(t *testing.T) {
	r := newOutputRun(t)
	if rc := r.a.runArgs("login", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	wantOutput(t, "stdout", r.names(r.a.out().String()), loginIntro+`If no page appears, open this address in a browser ON THIS COMPUTER:

  <URL>

The approval comes back to 127.0.0.1:<PORT> on this computer.
Press "Allow" only if you just ran this command.
Waiting for approval...
`+loginDone)
	wantOutput(t, "stderr", r.a.errs().String(), "")
}

func TestOutputLoginInARemoteShell(t *testing.T) {
	r := newOutputRun(t)
	r.a.getenv = func(k string) string { return map[string]string{"SSH_TTY": "/dev/pts/3"}[k] }
	if rc := r.a.runArgs("login", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	wantOutput(t, "stdout", r.names(r.a.out().String()), loginIntro+`This looks like a remote shell (SSH_CONNECTION or SSH_TTY is set). The
approval comes back to 127.0.0.1:<PORT> on THIS machine, so a browser on
another computer cannot finish it by itself.

The simplest way is to run login on the computer you sit at instead. If you
cannot, and nobody else logs in to this machine, forward the port:

1. On your own computer, run this, keeping the 127.0.0.1: in front:

  ssh -L 127.0.0.1:<PORT>:127.0.0.1:<PORT> <user>@<this host>

2. Open this address in the browser on your own computer:

  <URL>

3. Press "Allow" there only if you just ran af-ssh-helper login yourself.
   Then end that tunnel, and never add -g to it.

Waiting for approval...
`+loginDone)
}

func TestOutputLoginBeforeTheWorkspaceEverStarted(t *testing.T) {
	r := newOutputRun(t)
	r.f.hostSt = "never"
	if rc := r.a.runArgs("login", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	_, got, _ := strings.Cut(r.names(r.a.out().String()), "Waiting for approval...\n")
	wantOutput(t, "stdout after the approval", got, `
OK  Signed in
  Device: test-box (<KEY>)
  Tenant: team-a

Next:

1. Start your Workspace once if it has never run, then pin its host key:

  af-ssh-helper trust <ORIGIN> --tenant team-a

2. Add it to OpenSSH:

  af-ssh-helper config <ORIGIN> --tenant team-a --write

`)
}

func TestOutputTrust(t *testing.T) {
	r := newOutputRun(t)
	r.f.hostSt = "never"
	if rc := r.a.runArgs("login", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}

	r.reset()
	if rc := r.a.runArgs("trust", r.f.origin); rc != exitRefused {
		t.Fatalf("rc=%d", rc)
	}
	wantOutput(t, "never started", r.names(r.a.errs().String()),
		`af-ssh-helper: the Workspace has never started, so there is no host key to pin.

To pin it, start it once from the Console, then run:

  af-ssh-helper trust <ORIGIN> --tenant team-a

`)

	r.f.hostSt = "trusted"
	r.reset()
	if rc := r.a.runArgs("trust", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	wantOutput(t, "pinned", r.names(r.a.out().String()), "OK  Pinned the Workspace's host key\n  Fingerprint: <HOSTKEY>\n")

	old := fingerprintOfLine(r.f.hostKey)
	r.f.hostKey = testHostKey(t)
	r.reset()
	if rc := r.a.runArgs("trust", r.f.origin); rc != exitRefused {
		t.Fatalf("rc=%d", rc)
	}
	wantOutput(t, "conflict, stdout", strings.ReplaceAll(r.names(r.a.out().String()), old, "<OLD>"),
		"A different host key is already pinned.\n  pinned:  <OLD>\n  offered: <HOSTKEY>\n")
	wantOutput(t, "conflict, stderr", r.names(r.a.errs().String()),
		`af-ssh-helper: not changed: a different host key is already pinned.

Only if you know the Workspace's key was rotated, check the fingerprints
above, then run:

  af-ssh-helper trust <ORIGIN> --tenant team-a --replace <HOSTKEY>

`)
}

// The block `config` prints without --write is appended to a file with `>>`: it is the block and
// nothing else. The preview of --write is the same block, indented.
func TestOutputConfig(t *testing.T) {
	r := newOutputRun(t)
	if rc := r.a.runArgs("login", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	r.reset()
	if rc := r.a.runArgs("config", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	block := r.a.out().String()
	d, err := r.a.store.loadDevice(r.f.origin)
	if err != nil {
		t.Fatal(err)
	}
	want, err := sshBlockFor("af-workspace", r.f.origin, r.a.exe, r.a.store.knownHostsPath(),
		r.a.store.primarySlot(r.f.origin).keyPath(), d.Alias, "linux", "team-a", d.Membership)
	if err != nil {
		t.Fatal(err)
	}
	wantOutput(t, "without --write", block, want)

	r.reset()
	if rc := r.a.runArgs("config", r.f.origin, "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	path, _ := r.a.sshConfigPath()
	indented := "  " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n  ") + "\n"
	wantOutput(t, "--write", r.a.out().String(), "Will add this block at the top of "+path+`
Other lines are not touched.

`+indented+`
OK  Wrote `+path+`

Next: connect

  ssh af-workspace

`)

	// Not confirmable: the command that does it is on its own line.
	r.reset()
	if rc := r.a.runArgs("config", r.f.origin, "--name", "other", "--write"); rc != exitUsage {
		t.Fatalf("rc=%d", rc)
	}
	wantOutput(t, "no terminal", r.names(r.a.errs().String()),
		`af-ssh-helper: not writing without confirmation.

Run it in a terminal, or add --yes:

  af-ssh-helper config <ORIGIN> --name other --write --yes

`)
}

func TestOutputNotSignedIn(t *testing.T) {
	const origin = "https://af.example.com"
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"trust"}, `af-ssh-helper: not signed in.

Sign in with the address of your Agent Fleet:

  af-ssh-helper login <https://your-agent-fleet>

`},
		{[]string{"config"}, `af-ssh-helper: not signed in.

Sign in with the address of your Agent Fleet:

  af-ssh-helper login <https://your-agent-fleet>

`},
		{[]string{"trust", origin}, `af-ssh-helper: not signed in to https://af.example.com.

Sign in:

  af-ssh-helper login https://af.example.com

`},
		// What a member reads through ssh.
		{[]string{"connect", origin, "--tenant", "team-b", "--membership", "mem_1"}, `af-ssh-helper: not signed in to https://af.example.com as tenant team-b.

Sign in:

  af-ssh-helper login https://af.example.com --tenant team-b

`},
	} {
		out.Reset()
		errOut.Reset()
		if rc := a.runArgs(tc.args...); rc != exitNotReady {
			t.Errorf("%v: rc=%d, want %d", tc.args, rc, exitNotReady)
		}
		wantOutput(t, strings.Join(tc.args, " "), errOut.String(), tc.want)
		wantOutput(t, strings.Join(tc.args, " ")+" (stdout)", out.String(), "")
	}
}

// With several devices and no terminal, each choice is a command that can be pasted as it is,
// with the options that were typed.
func TestOutputSeveralDevicesMatch(t *testing.T) {
	r := newOutputRun(t)
	r.f.withTenants("team-a", "team-b")
	for _, args := range [][]string{{"login", r.f.origin}, {"login", r.f.origin, "--tenant", "team-b"}} {
		if rc := r.a.runArgs(args...); rc != 0 {
			t.Fatalf("%v: rc=%d stderr=%s", args, rc, r.a.errs())
		}
	}
	r.reset()
	if rc := r.a.runArgs("config", "--write", "--name=work"); rc != exitUsage {
		t.Fatalf("rc=%d", rc)
	}
	r.page = ""
	wantOutput(t, "stderr", r.names(r.a.errs().String()), `af-ssh-helper: several devices match; name one.

  af-ssh-helper config <ORIGIN> --tenant team-a --write --name=work

  af-ssh-helper config <ORIGIN> --tenant team-b --write --name=work

`)
}
