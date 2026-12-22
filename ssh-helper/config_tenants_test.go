package main

import (
	"os"
	"strings"
	"testing"
)

func TestConfigWritesABlockPerTenantWithDifferentHostNames(t *testing.T) {
	f, a, pa, pb := twoTenants(t)
	if rc := a.runArgs("config", f.origin, "--tenant", "team-a", "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if rc := a.runArgs("config", f.origin, "--tenant", "team-b", "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	cfg, _ := a.sshConfigPath()
	body := readFile(t, cfg)
	for _, want := range []string{
		"Host af-workspace\n", "Host af-workspace-team-b\n",
		"connect '" + f.origin + "' --tenant 'team-a' --membership '" + pa.rec.Membership + "'",
		"connect '" + f.origin + "' --tenant 'team-b' --membership '" + pb.rec.Membership + "'",
		"HostKeyAlias " + pa.rec.Alias + "\n", "HostKeyAlias " + pb.rec.Alias + "\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("config lacks %q:\n%s", want, body)
		}
	}
	if !strings.Contains(body, "IdentityFile \""+pb.slot.keyPath()+"\"") {
		t.Errorf("team-b's block does not name its own key:\n%s", body)
	}
	if strings.Contains(a.out().String(), "Warning") {
		t.Errorf("two different Host names must not warn:\n%s", a.out())
	}
}

func TestConfigWithSeveralTenantsAndNoSelectorListsThemWithoutATerminal(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	before := len(f.requests(""))
	rc := a.runArgs("config", f.origin)
	msg := a.errs().String()
	if rc != exitUsage || !strings.Contains(msg, f.origin+" --tenant team-a") || !strings.Contains(msg, f.origin+" --tenant team-b") {
		t.Fatalf("rc=%d stderr=%s", rc, msg)
	}
	if len(f.requests("")) != before {
		t.Fatal("listing asked the server")
	}
}

func TestConfigWarnsWhenAReplacedBlockPointedAtAnotherAddress(t *testing.T) {
	f1 := newFake(t, false)
	f2 := newFake(t, false)
	a, _, _ := testApp(t, f1)
	b, _, _ := testApp(t, f2)
	b.store, b.sshConfigPath = a.store, a.sshConfigPath
	loginOK(t, a, f1)
	loginOK(t, b, f2)
	if rc := a.runArgs("config", f1.origin, "--write", "--yes"); rc != 0 {
		t.Fatal(rc)
	}
	cfg, _ := a.sshConfigPath()
	first := readFile(t, cfg)
	b.out().Reset()
	// The same default Host name for another address: #6604.
	if rc := b.runArgs("config", f2.origin, "--write", "--yes"); rc != 0 {
		t.Fatalf("--yes must still write: rc=%d stderr=%s", rc, b.stderr)
	}
	out := b.out().String()
	if !strings.Contains(out, "Warning") || !strings.Contains(out, f1.origin) || !strings.Contains(out, f2.origin) || !strings.Contains(out, "--name") {
		t.Fatalf("no useful warning:\n%s", out)
	}
	if got := readFile(t, cfg); got == first || !strings.Contains(got, f2.origin) || strings.Contains(got, f1.origin) {
		t.Fatalf("the block was not replaced:\n%s", got)
	}
	// Writing the same block again says nothing and changes nothing.
	b.out().Reset()
	if rc := b.runArgs("config", f2.origin, "--write", "--yes"); rc != 0 || strings.Contains(b.out().String(), "Warning") {
		t.Fatalf("rc=%d out=%s", rc, b.out())
	}
}

func TestConfigDoesNotWarnWhenTheSameDeviceIsWrittenAgain(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	for i := 0; i < 2; i++ {
		a.out().Reset()
		if rc := a.runArgs("config", f.origin, "--tenant", "team-b", "--write", "--yes"); rc != 0 || strings.Contains(a.out().String(), "Warning") {
			t.Fatalf("run %d: rc=%d out=%s", i, rc, a.out())
		}
	}
}

func TestConfigWarnsWhenTheOldBlockNamedAnotherTenantUnderTheSameName(t *testing.T) {
	f, a, _, pb := twoTenants(t)
	// A block made by 0.1.x for the address (no selector) means the primary by the current claim.
	cfg, _ := a.sshConfigPath()
	old, _ := sshBlock("af-workspace", f.origin, a.exe, a.store.knownHostsPath(), "/k", "alias", "linux")
	if err := os.MkdirAll(cfg[:strings.LastIndex(cfg, "/")], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	// Writing team-b under the name the primary's block holds: a different binding.
	a.out().Reset()
	if rc := a.runArgs("config", f.origin, "--tenant", "team-b", "--name", "af-workspace", "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if !strings.Contains(a.out().String(), "Warning") {
		t.Fatalf("a replaced block that pointed at the primary must warn:\n%s", a.out())
	}
	_ = pb
}

func TestConfigWarnsWhenTheOldProxyCommandCannotBeRead(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	loginOK(t, a, f)
	cfg, _ := a.sshConfigPath()
	_ = os.MkdirAll(cfg[:strings.LastIndex(cfg, "/")], 0o700)
	garbage := "# >>> af-ssh-helper af-workspace >>>\nHost af-workspace\n  ProxyCommand 'unterminated connect\n# <<< af-ssh-helper af-workspace <<<\n"
	_ = os.WriteFile(cfg, []byte(garbage), 0o600)
	a.out().Reset()
	if rc := a.runArgs("config", f.origin, "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if !strings.Contains(a.out().String(), "cannot read") {
		t.Fatalf("out:\n%s", a.out())
	}
}

func TestProxyCommandParserReadsWhatTheHelperWrites(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		blk, err := sshBlockFor("n", "https://af.example.com", `/opt/it's here/af-ssh-helper`, "/k", "/key", "alias", goos, "team-a", "mem_1")
		if goos == "windows" {
			blk, err = sshBlockFor("n", "https://af.example.com", `C:\Program Files\af\af-ssh-helper.exe`, "/k", "/key", "alias", goos, "team-a", "mem_1")
		}
		if err != nil {
			t.Fatal(err)
		}
		tg, found, ok := existingTarget(blk, "n")
		if !found || !ok || tg.origin != "https://af.example.com" || tg.slug != "team-a" || tg.membership != "mem_1" {
			t.Errorf("%s: target = %+v found=%v ok=%v", goos, tg, found, ok)
		}
	}
}

// A block from helper 0.1.x names no tenant, and means the address's first tenant by the claim. Writing
// that same tenant's block over it is not a replacement of one target by another, so nothing warns;
// the rewrite itself still happens, because the new block carries the tenant.
func TestConfigDoesNotWarnWhenAnOldBlockMeansTheSameDevice(t *testing.T) {
	f, a, _, _ := twoTenants(t)
	cfg, _ := a.sshConfigPath()
	old, _ := sshBlock("af-workspace", f.origin, a.exe, a.store.knownHostsPath(), "/k", "alias", "linux")
	if err := os.MkdirAll(cfg[:strings.LastIndex(cfg, "/")], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	a.out().Reset()
	if rc := a.runArgs("config", f.origin, "--tenant", "team-a", "--write", "--yes"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if strings.Contains(a.out().String(), "Warning") {
		t.Fatalf("the same device warned:\n%s", a.out())
	}
	if got := readFile(t, cfg); got == old || !strings.Contains(got, "--tenant 'team-a'") {
		t.Fatalf("the block was not rewritten:\n%s", got)
	}
}
