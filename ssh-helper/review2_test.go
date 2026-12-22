package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What is printed for a person to paste is a whole command or none: a value from an argument, a
// record, a file name or a server's answer can neither add a line nor be dropped from a command.

// twoTenantRun is a computer signed in to two tenants of one address, without a terminal.
func twoTenantRun(t *testing.T) *outputRun {
	t.Helper()
	r := newOutputRun(t)
	r.f.withTenants("team-a", "team-b")
	for _, args := range [][]string{{"login", r.f.origin}, {"login", r.f.origin, "--tenant", "team-b"}} {
		if rc := r.a.runArgs(args...); rc != 0 {
			t.Fatalf("%v: rc=%d stderr=%s", args, rc, r.a.errs())
		}
	}
	r.reset()
	return r
}

// commandLines are the lines a member would select and paste.
func commandLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "  af-ssh-helper ") || strings.HasPrefix(l, "  '") || strings.HasPrefix(l, "  & ") {
			out = append(out, l)
		}
	}
	return out
}

func noLine(t *testing.T, out, injected string) {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == injected {
			t.Errorf("a value made a line of its own:\n%s", out)
		}
	}
}

func TestAnUnpasteableArgumentLeavesNoCommand(t *testing.T) {
	r := twoTenantRun(t)
	if rc := r.a.runArgs("trust", "--replace", "SHA256:x\nrm -rf ~"); rc != exitUsage {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	got := r.a.errs().String()
	noLine(t, got, "rm -rf ~")
	if c := commandLines(got); len(c) != 0 {
		t.Errorf("a command is printed with the value missing or broken: %q", c)
	}
	if !strings.Contains(got, `(no command shown: one of its values cannot be pasted: "SHA256:x\nrm -rf ~")`) {
		t.Errorf("stderr:\n%s", got)
	}
}

func TestAnAddressTypedWithLineBreaksIsShownInItsCanonicalForm(t *testing.T) {
	r := twoTenantRun(t)
	for _, args := range [][]string{
		{"trust", "\n" + r.f.origin + "\n", "--tenant", "team-c"},
		{"config", "\n" + r.f.origin + "\n", "--tenant", "team-c"},
		{"logout", "\n" + r.f.origin + "\n", "--fingerprint", "SHA256:none"},
	} {
		r.reset()
		if rc := r.a.runArgs(args...); rc != exitNotReady {
			t.Fatalf("%v: rc=%d stderr=%s", args, rc, r.a.errs())
		}
		got := r.a.errs().String()
		if strings.Contains(got, "\n"+r.f.origin) || strings.Contains(got, "'\n") {
			t.Errorf("%v: the typed line breaks are shown again:\n%q", args, got)
		}
	}
}

func TestARecordsFingerprintCannotAddALine(t *testing.T) {
	r := twoTenantRun(t)
	dir := r.a.store.originDir(r.f.origin)
	d, err := r.a.store.loadDevice(r.f.origin)
	if err != nil {
		t.Fatal(err)
	}
	d.Fingerprint = "SHA256:x\nrm -rf ~\n"
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSecret(filepath.Join(dir, "device.json"), data); err != nil {
		t.Fatal(err)
	}
	// Without the key file the record's own value is the one shown.
	if err := os.Remove(filepath.Join(dir, "key")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"logout"}, {"logout", "--fingerprint", "SHA256:none"}} {
		r.reset()
		r.a.runArgs(args...)
		got := r.a.errs().String()
		noLine(t, got, "rm -rf ~")
		for _, c := range commandLines(got) {
			if strings.Contains(c, "SHA256:x") {
				t.Errorf("%v: a command holds the broken value: %q", args, c)
			}
		}
	}
}

// Neither the bare name, which would run whatever the PATH finds, nor a path that cannot be pasted.
func TestAnUnpasteableProgramPathLeavesNoCommand(t *testing.T) {
	f := newFake(t, false)
	a, _, errOut := testApp(t, f)
	a.lookPath = offPath
	a.exe = "/tmp/a\nrm -rf ~\n/af-ssh-helper"
	for _, args := range [][]string{{"trust"}, {"update", "nonsense"}} {
		errOut.Reset()
		a.runArgs(args...)
		got := errOut.String()
		noLine(t, got, "rm -rf ~")
		if c := commandLines(got); len(c) != 0 {
			t.Errorf("%v: %q", args, c)
		}
		if !strings.Contains(got, `(no command shown: this program's path cannot be pasted: "/tmp/a\nrm -rf ~\n/af-ssh-helper")`) {
			t.Errorf("%v:\n%s", args, got)
		}
	}
}

func TestADeviceNameFromTheServerIsEscaped(t *testing.T) {
	r := newOutputRun(t)
	// A C1 control and a right-to-left override: neither is dropped from the name the server answers.
	r.f.deviceName = "lap\u009b31m\u202etop"
	if rc := r.a.runArgs("login", r.f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, r.a.errs())
	}
	got := r.a.out().String()
	if strings.ContainsRune(got, 0x9b) || strings.ContainsRune(got, 0x202e) {
		t.Errorf("the name reaches the terminal as it came:\n%q", got)
	}
	if !strings.Contains(got, `  Device: "lap\u009b31m\u202etop" (SHA256:`) {
		t.Errorf("stdout:\n%s", got)
	}
}

// `trust` and `config` take no --fingerprint, and the address alone would list the same devices
// again: no command is printed for a device that no words can single out.
func TestADeviceNoCommandCanNameIsNotSuggested(t *testing.T) {
	for _, cmd := range []string{"trust", "config"} {
		r := twoTenantRun(t)
		if err := writeSecret(filepath.Join(r.a.store.originDir(r.f.origin), "device.json"), []byte("{")); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{cmd}, {cmd, r.f.origin}} {
			r.reset()
			if rc := r.a.runArgs(args...); rc != exitUsage {
				t.Fatalf("%v: rc=%d stderr=%s", args, rc, r.a.errs())
			}
			got := r.a.errs().String()
			for _, c := range commandLines(got) {
				ok := strings.HasSuffix(c, "--tenant team-b") || strings.Contains(c, " logout ") && strings.HasSuffix(c, " --local")
				if !ok {
					t.Errorf("%v: %q does not name one device", args, c)
				}
			}
			text := oneLine(got)
			if !strings.Contains(text, "its record is damaged") || !strings.Contains(text, "in a terminal") {
				t.Errorf("%v:\n%s", args, got)
			}
		}
		// The suggested removal is one the helper accepts.
		var removal []string
		for _, c := range commandLines(r.a.errs().String()) {
			if strings.Contains(c, " logout ") {
				removal = strings.Fields(c)[1:]
			}
		}
		r.reset()
		if rc := r.a.runArgs(removal...); rc != 0 {
			t.Errorf("%v: rc=%d stderr=%s", removal, rc, r.a.errs())
		}
	}
}

func TestAnUnlabelledDeviceBesideAnotherIsNotNamedByTheAddress(t *testing.T) {
	a, _, _ := testApp(t, nil)
	const origin = "https://af.example.com"
	set := &originSet{origin: origin, views: []view{
		{origin: origin, state: stDevice, usable: true, rec: device{Origin: origin}},
		{origin: origin, state: stDevice, usable: true, rec: device{Origin: origin, Membership: "mem_1", Tenant: "team-b", Slot: "team-b"}},
	}}
	a.args = []string{"trust"}
	_, err := a.choose([]candidate{{set: set, v: &set.views[0]}, {set: set, v: &set.views[1]}}, false)
	if err == nil {
		t.Fatal("no error")
	}
	c := commandLines(err.Error())
	if len(c) != 1 || c[0] != "  af-ssh-helper trust "+origin+" --tenant team-b" {
		t.Errorf("commands %q in:\n%s", c, err)
	}
	if !strings.Contains(oneLine(err.Error()), "it is not labelled") {
		t.Errorf("message:\n%s", err)
	}
}

// `& '...'` is PowerShell syntax; the member is told once per message.
func TestAQuotedCommandOnWindowsSaysItIsForPowerShell(t *testing.T) {
	a, _, errOut := testApp(t, nil)
	const note = "Paste a command that starts with & into PowerShell, not cmd.exe."
	two := func() string {
		errOut.Reset()
		a.finish("login", a.signInAgain(exitRefused, "this device was revoked.", "", device{Origin: "https://af.example.com"}, "--local"))
		return errOut.String()
	}
	a.goos = "windows"
	if got := two(); strings.Contains(got, note) {
		t.Errorf("a bare command needs no note:\n%s", got)
	}
	a.lookPath = offPath
	if got := two(); strings.Count(got, note) != 1 || !strings.HasSuffix(got, "\n\n"+note+"\n") {
		t.Errorf("stderr:\n%s", got)
	}
}

// The preview and the result of `config --write` show paths and the block; none of it can add a
// line or drive the terminal. The file, and the block printed without --write, are not touched by
// that.
func TestConfigEscapesWhatItShowsAndWritesTheBlockAsItIs(t *testing.T) {
	f := newFake(t, false)
	a, out, errOut := testApp(t, f)
	loginOK(t, a, f)
	a.exe = "/opt/h\x1b[31m/af-ssh-helper"
	cfg := filepath.Join(t.TempDir(), "a\nrm -rf ~\n", ".ssh", "config")
	a.sshConfigPath = func() (string, error) { return cfg, nil }

	out.Reset()
	if rc := a.runArgs("config", f.origin); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	block := out.String()
	if !strings.Contains(block, a.exe) {
		t.Fatalf("the printed block is not the real one:\n%q", block)
	}

	shown := func(args ...string) string {
		out.Reset()
		if rc := a.runArgs(args...); rc != 0 {
			t.Fatalf("%v: rc=%d stderr=%s", args, rc, errOut)
		}
		got := out.String()
		noLine(t, got, "rm -rf ~")
		if strings.ContainsRune(got, 0x1b) {
			t.Errorf("%v: an escape reaches the terminal:\n%q", args, got)
		}
		return got
	}
	got := shown("config", f.origin, "--write", "--yes")
	for _, want := range []string{"Will add this block at the top of \"", "OK  Wrote \"", `\x1b[31m`} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	written, err := os.ReadFile(cfg)
	if err != nil || !strings.Contains(string(written), block) {
		t.Errorf("the file does not hold the block as printed (%v):\n%q", err, written)
	}
	if got := shown("config", f.origin, "--write", "--yes"); !strings.Contains(got, "already has this block") {
		t.Errorf("output:\n%s", got)
	}

	// A config that cannot be read: the error names the path.
	bad := filepath.Join(t.TempDir(), "b\nrm -rf ~\n")
	if err := os.MkdirAll(bad, 0o700); err != nil {
		t.Fatal(err)
	}
	a.sshConfigPath = func() (string, error) { return bad, nil }
	errOut.Reset()
	if rc := a.runArgs("config", f.origin, "--write", "--yes"); rc != exitFailed {
		t.Fatalf("rc=%d stderr=%s", rc, errOut)
	}
	noLine(t, errOut.String(), "rm -rf ~")
}
