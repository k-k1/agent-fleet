package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// needTool skips locally and fails in CI (which sets AF_REQUIRE_INSTALLER_TESTS), so a
// runner that lost a tool cannot turn the installer tests into silent passes.
func needTool(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if _, err := exec.LookPath(n); err != nil {
			if os.Getenv("AF_REQUIRE_INSTALLER_TESTS") != "" {
				t.Fatalf("%s is required in CI", n)
			}
			t.Skipf("no %s", n)
		}
	}
}

type shRun struct {
	out  string
	err  error
	home string
	dir  string // the install directory
}

// runInstallSh stamps the committed installer for f's key and channel (unless raw is set)
// and runs it the way a member does: piped into sh, in an empty HOME.
func runInstallSh(t *testing.T, f *fixture, channel string, extraEnv ...string) shRun {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	needTool(t, "sh", "curl", "ssh-keygen")
	src, err := os.ReadFile(filepath.Join("..", "install", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(src)
	if channel != "raw" {
		script, err = Stamp(script, f.pub, channel)
		if err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	c := exec.Command("sh")
	c.Stdin = strings.NewReader(script)
	c.Env = append([]string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home, "CURL_CA_BUNDLE=" + f.caFile}, extraEnv...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	return shRun{out: out.String(), err: err, home: home, dir: filepath.Join(home, ".local", "bin")}
}

func (r shRun) refused(t *testing.T) {
	t.Helper()
	if r.err == nil {
		t.Fatalf("installer succeeded:\n%s", r.out)
	}
	if _, ok := r.err.(*exec.ExitError); !ok {
		t.Fatalf("installer did not run: %v", r.err)
	}
	// Nothing installed: no helper, and no half-written file next to it.
	if es, err := os.ReadDir(r.dir); err == nil && len(es) > 0 {
		t.Errorf("files left in %s: %v\n%s", r.dir, es, r.out)
	}
	// No temp directory left behind either (TMPDIR is the home).
	if es, _ := filepath.Glob(filepath.Join(r.home, "af-ssh-helper.*")); len(es) > 0 {
		t.Errorf("temp directory left: %v", es)
	}
}

func TestInstallShInstallsAndUpgrades(t *testing.T) {
	f := newFixture(t)
	r := runInstallSh(t, f, f.Channel)
	if r.err != nil {
		t.Fatalf("install failed: %v\n%s", r.err, r.out)
	}
	got, err := os.ReadFile(filepath.Join(r.dir, "af-ssh-helper"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, f.files["/ch/"+platformName()]) {
		t.Errorf("installed file is not this platform's build")
	}
	if fi, _ := os.Stat(filepath.Join(r.dir, "af-ssh-helper")); fi.Mode()&0o111 == 0 {
		t.Error("not executable")
	}
	for _, want := range []string{"installing for", "checking the signature", "is not on your PATH", "af-ssh-helper login"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("output lacks %q:\n%s", want, r.out)
		}
	}
	if es, _ := os.ReadDir(r.dir); len(es) != 1 {
		t.Errorf("expected exactly the helper in %s, got %v", r.dir, es)
	}

	// Upgrade: same command, an existing (older) file is replaced.
	home := t.TempDir()
	dir := filepath.Join(home, "bin")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "af-ssh-helper"), []byte("old"), 0o755)
	r2 := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "PATH="+dir+":"+os.Getenv("PATH"))
	if r2.err != nil {
		t.Fatalf("upgrade failed: %v\n%s", r2.err, r2.out)
	}
	got, _ = os.ReadFile(filepath.Join(dir, "af-ssh-helper"))
	if !bytes.Equal(got, f.files["/ch/"+platformName()]) {
		t.Error("upgrade did not replace the file")
	}
	if strings.Contains(r2.out, "is not on your PATH") {
		t.Error("PATH hint printed although the directory is on PATH")
	}
}

func TestInstallShRefusesTamperedFile(t *testing.T) {
	f := newFixture(t)
	k := "/ch/" + platformName()
	b := append([]byte(nil), f.files[k]...)
	b[len(b)-2] ^= 0xff // same size, different content: only the sha256 can tell
	f.files[k] = b
	r := runInstallSh(t, f, f.Channel)
	r.refused(t)
	if !strings.Contains(r.out, "checksum") {
		t.Errorf("expected a checksum refusal:\n%s", r.out)
	}
}

func TestInstallShRefusesWrongSize(t *testing.T) {
	f := newFixture(t)
	k := "/ch/" + platformName()
	f.files[k] = append(f.files[k], 'x')
	r := runInstallSh(t, f, f.Channel)
	r.refused(t)
	if !strings.Contains(r.out, "wrong size") {
		t.Errorf("expected a size refusal:\n%s", r.out)
	}
}

func TestInstallShRefusesTamperedManifest(t *testing.T) {
	f := newFixture(t)
	// Point this platform at a file the attacker controls, with a matching checksum.
	evil := []byte("evil binary")
	f.files["/ch/"+platformName()] = evil
	m := f.files["/ch/manifest.json"]
	parsed, _ := ParseManifest(m)
	for i := range parsed.Files {
		if parsed.Files[i].Name == platformName() {
			parsed.Files[i].SHA256 = sha(evil)
			parsed.Files[i].Size = int64(len(evil))
		}
	}
	f.files["/ch/manifest.json"], _ = parsed.Marshal() // signatures are the old ones
	r := runInstallSh(t, f, f.Channel)
	r.refused(t)
	if !strings.Contains(r.out, "not signed by the release key") {
		t.Errorf("expected a signature refusal:\n%s", r.out)
	}
}

func TestInstallShRefusesWrongKey(t *testing.T) {
	f := newFixture(t)
	other, _ := newKey(t)
	f.publish(other) // a complete, consistent release, signed by a key the script does not pin
	r := runInstallSh(t, f, f.Channel)
	r.refused(t)
	if !strings.Contains(r.out, "not signed by the release key") {
		t.Errorf("expected a signature refusal:\n%s", r.out)
	}
}

func TestInstallShRefusesHTTPChannelWithoutAnyRequest(t *testing.T) {
	f := newFixture(t)
	r := runInstallSh(t, f, "https://example.com/ch", "AF_SSH_HELPER_CHANNEL=http://127.0.0.1:1/ch")
	r.refused(t)
	if !strings.Contains(r.out, "not https") {
		t.Errorf("expected an https refusal:\n%s", r.out)
	}
	if n := f.hits.Load(); n != 0 {
		t.Errorf("server was contacted %d times", n)
	}
}

func TestInstallShRefusesHTTPDownloadURLInSignedManifest(t *testing.T) {
	f := newFixture(t)
	m, _ := ParseManifest(f.files["/ch/manifest.json"])
	for i := range m.Files {
		m.Files[i].URL = "http://127.0.0.1:1/" + m.Files[i].Name
	}
	mb, _ := m.Marshal()
	f.files["/ch/manifest.json"] = mb
	f.files["/ch/manifest.json.sshsig"] = SignSSH(f.priv, mb) // correctly signed, but plain http
	r := runInstallSh(t, f, f.Channel)
	r.refused(t)
	if !strings.Contains(r.out, "not https") {
		t.Errorf("expected an https refusal:\n%s", r.out)
	}
}

func TestInstallShRefusesAnUnstampedCopy(t *testing.T) {
	f := newFixture(t)
	r := runInstallSh(t, f, "raw")
	r.refused(t)
	if !strings.Contains(r.out, "no release key") {
		t.Errorf("unexpected output:\n%s", r.out)
	}
}

func TestInstallShFilesMirror(t *testing.T) {
	f := newFixture(t)
	// The signed manifest names a host that is gone; the mirror serves the same bytes.
	m, _ := ParseManifest(f.files["/ch/manifest.json"])
	for i := range m.Files {
		m.Files[i].URL = "https://example.invalid/" + m.Files[i].Name
	}
	mb, _ := m.Marshal()
	f.files["/ch/manifest.json"] = mb
	f.files["/ch/manifest.json.sshsig"] = SignSSH(f.priv, mb)
	if r := runInstallSh(t, f, f.Channel); r.err == nil {
		t.Fatalf("expected the dead host to fail:\n%s", r.out)
	}
	r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_FILES="+f.Channel)
	if r.err != nil {
		t.Fatalf("mirror install failed: %v\n%s", r.err, r.out)
	}
}
