package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigPrintsTheHostBlock(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	a.out().Reset()
	if rc := a.runArgs("config"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	got := a.out().String()
	for _, want := range []string{
		"Host af-workspace\n",
		"  User dev\n",
		"  ProxyCommand '" + a.exe + "' connect '" + f.origin + "'\n",
		`  IdentityFile "` + filepath.Join(a.store.originDir(f.origin), "key") + `"` + "\n",
		"  IdentitiesOnly yes\n",
		`  GlobalKnownHostsFile "` + a.store.knownHostsPath() + `"` + "\n",
		"  HostKeyAlias " + d.Alias + "\n",
		`  UserKnownHostsFile "` + a.store.knownHostsPath() + `"` + "\n",
		"  StrictHostKeyChecking yes\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if !filepath.IsAbs(a.exe) {
		t.Error("the ProxyCommand must use the absolute path of this binary")
	}
	if cfg, _ := a.sshConfigPath(); fileExists(cfg) {
		t.Fatal("printing the block wrote the ssh config")
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestConfigWriteIsIdempotentAndKeepsOtherLines(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	cfg, _ := a.sshConfigPath()
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	before := "Host other\n  HostName example.com\n\nHost *\n  ServerAliveInterval 30"
	if err := os.WriteFile(cfg, []byte(before), 0o640); err != nil {
		t.Fatal(err)
	}
	if rc := a.runArgs("config", "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	first := readFile(t, cfg)
	// The block goes first, so it wins over a later "Host *"; the user's lines follow untouched.
	if !strings.HasPrefix(first, "# >>> af-ssh-helper af-workspace >>>") || !strings.HasSuffix(first, "\n\n"+before+"\n") {
		t.Fatalf("the existing lines were changed or the block is not first:\n%s", first)
	}
	if strings.Count(first, "# >>> af-ssh-helper af-workspace >>>") != 1 {
		t.Fatalf("block count:\n%s", first)
	}
	if fi, _ := os.Stat(cfg); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, want the file's own 0640 kept", fi.Mode().Perm())
	}

	a.out().Reset()
	if rc := a.runArgs("config", "--write", "--yes"); rc != 0 || !strings.Contains(a.out().String(), "nothing to do") {
		t.Fatalf("second run rc=%d out=%s", rc, a.out())
	}
	if readFile(t, cfg) != first {
		t.Fatal("a second --write changed the file")
	}

	// A different binary path replaces the block in place, without growing the file.
	a.exe = filepath.Join(filepath.Dir(a.exe), "moved", "af-ssh-helper")
	if rc := a.runArgs("config", "--write", "--yes"); rc != 0 {
		t.Fatal(rc)
	}
	second := readFile(t, cfg)
	if !strings.Contains(second, "moved") || strings.Count(second, "ProxyCommand") != 1 || !strings.HasSuffix(second, "\n\n"+before+"\n") {
		t.Fatalf("block was not replaced in place:\n%s", second)
	}
}

func TestConfigWriteShowsWhatItWillDoAndAsks(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	cfg, _ := a.sshConfigPath()

	// Not a terminal and no --yes: refuses, writes nothing.
	if rc := a.runArgs("config", "--write"); rc != exitUsage || fileExists(cfg) {
		t.Fatalf("rc=%d exists=%v", rc, fileExists(cfg))
	}
	if !strings.Contains(a.out().String(), "Will add this block at the top of "+cfg) {
		t.Errorf("the plan is not shown:\n%s", a.out())
	}
	// A terminal that answers no.
	a.interactive = true
	a.stdin = strings.NewReader("n\n")
	if rc := a.runArgs("config", "--write"); rc == 0 || fileExists(cfg) {
		t.Fatalf("a refused confirmation wrote the file (rc=%d)", rc)
	}
	a.stdin = strings.NewReader("y\n")
	if rc := a.runArgs("config", "--write"); rc != 0 || !fileExists(cfg) {
		t.Fatalf("rc=%d", rc)
	}
}

func TestConfigKeepsWindowsLineEndings(t *testing.T) {
	block := "# >>> af-ssh-helper x >>>\nHost x\n# <<< af-ssh-helper x <<<\n"
	out, replaced, err := applySSHBlock("Host a\r\n  User u\r\n", "x", block)
	if err != nil || replaced {
		t.Fatal(err, replaced)
	}
	if strings.Contains(strings.ReplaceAll(out, "\r\n", ""), "\n") {
		t.Fatalf("mixed line endings: %q", out)
	}
}

func TestConfigRefusesDamagedMarkers(t *testing.T) {
	block := "# >>> af-ssh-helper x >>>\nHost x\n# <<< af-ssh-helper x <<<\n"
	if _, _, err := applySSHBlock("# >>> af-ssh-helper x >>>\nHost x\n", "x", block); err == nil {
		t.Error("a block without an end marker was accepted")
	}
	if _, _, err := applySSHBlock(block+block, "x", block); err == nil {
		t.Error("a duplicated begin marker was accepted")
	}
}

func TestRemoveSSHBlocksLeavesEverythingElse(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	body := "Host a\n  User u\n# >>> af-ssh-helper x >>>\nHost x\n# <<< af-ssh-helper x <<<\nHost b\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := removeSSHBlocks(p)
	if err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if got := readFile(t, p); got != "Host a\n  User u\nHost b\n" {
		t.Fatalf("got %q", got)
	}
	if n, err := removeSSHBlocks(filepath.Join(t.TempDir(), "none")); err != nil || n != 0 {
		t.Fatal("a missing file is not an error", n, err)
	}
}

func TestConfigQuoting(t *testing.T) {
	cases := []struct{ name, goos, path, wantProxy, wantFile string }{
		{"unix plain", "linux", "/home/me/bin/af-ssh-helper", `'/home/me/bin/af-ssh-helper'`, `"/home/me/.config/af-ssh-helper/known_hosts"`},
		{"unix space and quote", "linux", "/home/o'brien/my bin/af", `'/home/o'\''brien/my bin/af'`, ""},
		{"unix percent", "darwin", "/Users/a%b/af", `'/Users/a%%b/af'`, ""},
		{"windows with spaces", "windows", `C:\Users\Jane Doe\AppData\Local\af-ssh-helper.exe`, `"C:\Users\Jane Doe\AppData\Local\af-ssh-helper.exe"`, ""},
	}
	for _, tc := range cases {
		got, err := quoteProxyCommand(tc.path, tc.goos)
		if err != nil || got != tc.wantProxy {
			t.Errorf("%s: ProxyCommand %q (%v), want %q", tc.name, got, err, tc.wantProxy)
		}
	}
	// ssh splits UserKnownHostsFile itself: Windows paths go with forward slashes, no escapes.
	if got, _ := quoteConfigPath(`C:\Users\Jane Doe\AppData\Roaming\af-ssh-helper\known_hosts`, "windows"); got != `"C:/Users/Jane Doe/AppData/Roaming/af-ssh-helper/known_hosts"` {
		t.Errorf("windows known_hosts: %s", got)
	}
	if got, _ := quoteConfigPath(`/tmp/a "b"\c`, "linux"); got != `"/tmp/a \"b\"\\c"` {
		t.Errorf("unix known_hosts: %s", got)
	}
	for _, bad := range []string{"", "a\nb"} {
		if _, err := quoteProxyCommand(bad, "linux"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := quoteProxyCommand(`C:\a"b\x.exe`, "windows"); err == nil {
		t.Error("a quote in a Windows path was accepted")
	}
	b, err := sshBlock("af-workspace", "https://af.example.com", `C:\Program Files\af\af-ssh-helper.exe`, `C:\Users\me\AppData\Roaming\af-ssh-helper\known_hosts`, `C:\Users\me\AppData\Roaming\af-ssh-helper\origins\x\key`, "af-ssh-af.example.com", "windows")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b, `ProxyCommand "C:\Program Files\af\af-ssh-helper.exe" connect "https://af.example.com"`) ||
		!strings.Contains(b, `UserKnownHostsFile "C:/Users/me/AppData/Roaming/af-ssh-helper/known_hosts"`) ||
		!strings.Contains(b, `IdentityFile "C:/Users/me/AppData/Roaming/af-ssh-helper/origins/x/key"`) {
		t.Fatalf("windows block:\n%s", b)
	}
}

func TestConfigRejectsABadHostName(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	for _, bad := range []string{"a b", "x\nHost *", "*", "-oProxyCommand=x", ""} {
		if bad == "" {
			continue
		}
		if rc := a.runArgs("config", "--name", bad); rc != exitUsage {
			t.Errorf("--name %q: rc=%d", bad, rc)
		}
	}
}
