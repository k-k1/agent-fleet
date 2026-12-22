package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode"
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

// oneliner returns the first fenced block of the given language in oneliners.md, the
// commands the guide and the Console show, with the channel URL filled in.
func oneliner(t *testing.T, lang, channel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "install", "oneliners.md"))
	if err != nil {
		t.Fatal(err)
	}
	// A Windows checkout has CRLF line endings.
	doc := strings.ReplaceAll(string(b), "\r\n", "\n")
	_, rest, ok := strings.Cut(doc, "```"+lang+"\n")
	if !ok {
		t.Fatalf("no %s block in oneliners.md", lang)
	}
	block, _, _ := strings.Cut(rest, "\n```")
	return strings.ReplaceAll(strings.TrimSpace(block), "<CHANNEL_URL>", channel)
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
	if !bytes.Equal(got, f.files["/ch/"+f.platformName()]) {
		t.Errorf("installed file is not this platform's build")
	}
	if fi, _ := os.Stat(filepath.Join(r.dir, "af-ssh-helper")); fi.Mode()&0o111 == 0 {
		t.Error("not executable")
	}
	for _, want := range []string{"installing for", "checking the signature", "is not on your PATH"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("output lacks %q:\n%s", want, r.out)
		}
	}
	// Off the PATH the member can go on in this very shell: the line to put the directory on the
	// PATH for it, and a next step that names the file in full.
	for _, want := range []string{
		"For this shell only:\n\n  export PATH='" + r.dir + `':"$PATH"` + "\n\n",
		"\nNext: sign in this computer\n\n  '" + r.dir + "/af-ssh-helper' login <URL of your Agent Fleet>\n\n",
	} {
		if !strings.Contains(r.out, want) {
			t.Errorf("output lacks %q:\n%s", want, r.out)
		}
	}
	if strings.Contains(r.out, "  af-ssh-helper login") {
		t.Errorf("the next step does not work off the PATH:\n%s", r.out)
	}
	if es, _ := os.ReadDir(r.dir); len(es) != 1 {
		t.Errorf("expected exactly the helper in %s, got %v", r.dir, es)
	}

	// Upgrade: same command, an existing (older) file is replaced.
	home := t.TempDir()
	dir := filepath.Join(home, "bin")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "af-ssh-helper"), []byte("#!/bin/sh\necho 'af-ssh-helper 1.0.0'\n"), 0o755)
	r2 := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "PATH="+dir+":"+os.Getenv("PATH"))
	if r2.err != nil {
		t.Fatalf("upgrade failed: %v\n%s", r2.err, r2.out)
	}
	got, _ = os.ReadFile(filepath.Join(dir, "af-ssh-helper"))
	if !bytes.Equal(got, f.files["/ch/"+f.platformName()]) {
		t.Error("upgrade did not replace the file")
	}
	if strings.Contains(r2.out, "is not on your PATH") {
		t.Error("PATH hint printed although the directory is on PATH")
	}
	if !strings.Contains(r2.out, "\nNext: sign in this computer\n\n  af-ssh-helper login <URL of your Agent Fleet>\n\n") || strings.Contains(r2.out, `" login`) {
		t.Errorf("the plain next step is gone although the directory is on PATH:\n%s", r2.out)
	}
}

func TestInstallShRefusesTamperedFile(t *testing.T) {
	f := newFixture(t)
	k := "/ch/" + f.platformName()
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
	k := "/ch/" + f.platformName()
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
	f.files["/ch/"+f.platformName()] = evil
	m := f.files["/ch/manifest.json"]
	parsed, _ := ParseManifest(m)
	for i := range parsed.Files {
		if parsed.Files[i].Name == f.platformName() {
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

func TestInstallShOneLiner(t *testing.T) {
	needTool(t, "sh", "curl", "ssh-keygen")
	f := newFixture(t)
	home := t.TempDir()
	c := exec.Command("sh", "-c", oneliner(t, "sh", f.Channel))
	c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home, "CURL_CA_BUNDLE=" + f.caFile}
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("the documented one-liner failed: %v\n%s", err, out)
	}
	if got, err := os.ReadFile(filepath.Join(home, ".local", "bin", "af-ssh-helper")); err != nil || !bytes.Equal(got, f.files["/ch/"+f.platformName()]) {
		t.Fatalf("not installed (%v)", err)
	}
}

func TestInstallShRefusesARedirectToHTTP(t *testing.T) {
	f := newFixture(t)
	n := f.redirectToHTTP()
	r := runInstallSh(t, f, f.Channel)
	r.refused(t)
	if n.Load() != 0 {
		t.Errorf("the http side was requested %d times", n.Load())
	}
}

// A hash tool that fails (or is a stub that does) must not read as a match.
func TestInstallShRefusesWhenTheHashToolFails(t *testing.T) {
	f := newFixture(t)
	stubs := t.TempDir()
	// The stub prints the right hash and then fails: only a script that checks the tool's
	// status, not just its output, refuses.
	stub := "#!/bin/sh\nPATH='" + os.Getenv("PATH") + "'\nout=$(sha256sum \"$@\" 2>/dev/null || shasum -a 256 \"$@\")\necho \"$out\"\nexit 1\n"
	for _, n := range []string{"sha256sum", "shasum"} {
		os.WriteFile(filepath.Join(stubs, n), []byte(stub), 0o755)
	}
	r := runInstallSh(t, f, f.Channel, "PATH="+stubs+":"+os.Getenv("PATH"))
	r.refused(t)
	if !strings.Contains(r.out, "checksum") {
		t.Errorf("expected a checksum failure:\n%s", r.out)
	}
}

func TestInstallShPrereleaseAndDowngrade(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bin")
	os.MkdirAll(dir, 0o755)
	installed := filepath.Join(dir, "af-ssh-helper")
	stand := func(v string) []byte { return []byte("#!/bin/sh\necho 'af-ssh-helper " + v + "'\n") }

	os.WriteFile(installed, stand("9.0.0"), 0o755)
	r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir)
	if r.err == nil || !strings.Contains(r.out, "newer than") {
		t.Fatalf("downgrade was not refused:\n%s", r.out)
	}
	if got, _ := os.ReadFile(installed); !bytes.Equal(got, stand("9.0.0")) {
		t.Error("the installed helper was changed")
	}
	if r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ALLOW_DOWNGRADE=1"); r.err != nil {
		t.Fatalf("explicit downgrade failed: %v\n%s", r.err, r.out)
	}
	// Same version, older, and a release candidate of the installed version are all fine to
	// move off of / onto as the rules say.
	os.WriteFile(installed, stand("1.2.3"), 0o755)
	if r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir); r.err != nil {
		t.Fatalf("reinstalling the same version failed: %v\n%s", r.err, r.out)
	}
	os.WriteFile(installed, stand("1.0.0"), 0o755)
	if r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir); r.err != nil {
		t.Fatalf("upgrade failed: %v\n%s", r.err, r.out)
	}

	f.version = "1.2.3-rc.1"
	f.publish(f.priv)
	r = runInstallSh(t, f, f.Channel)
	r.refused(t)
	if !strings.Contains(r.out, "pre-release") {
		t.Errorf("expected a pre-release refusal:\n%s", r.out)
	}
	if r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_ALLOW_PRERELEASE=1"); r.err != nil {
		t.Fatalf("explicit pre-release install failed: %v\n%s", r.err, r.out)
	}
	os.WriteFile(installed, stand("1.2.3"), 0o755)
	r = runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ALLOW_PRERELEASE=1")
	if r.err == nil || !strings.Contains(r.out, "newer than") {
		t.Fatalf("a candidate over its own release was not refused as a downgrade:\n%s", r.out)
	}
}

// Two installs at once into one directory must both end with a complete helper.
func TestInstallShConcurrentInstalls(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bin")
	done := make(chan shRun, 6)
	for i := 0; i < 6; i++ {
		go func() { done <- runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir) }()
	}
	for i := 0; i < 6; i++ {
		if r := <-done; r.err != nil {
			t.Errorf("an install failed: %v\n%s", r.err, r.out)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "af-ssh-helper"))
	if err != nil || !bytes.Equal(got, f.files["/ch/"+f.platformName()]) {
		t.Fatalf("final file is not the complete build (%v)", err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Errorf("leftovers in %s: %v", dir, es)
	}
}

// An installed helper whose version cannot be read is not assumed to be old.
func TestInstallShNeedsOptInOverAnUnknownVersion(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bin")
	os.MkdirAll(dir, 0o755)
	installed := filepath.Join(dir, "af-ssh-helper")
	junk := []byte("#!/bin/sh\nexit 3\n")
	os.WriteFile(installed, junk, 0o755)
	r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir)
	if r.err == nil || !strings.Contains(r.out, "cannot tell which version") {
		t.Fatalf("an unreadable installed version was overwritten:\n%s", r.out)
	}
	if got, _ := os.ReadFile(installed); !bytes.Equal(got, junk) {
		t.Error("the installed file changed")
	}
	if r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ALLOW_DOWNGRADE=1"); r.err != nil {
		t.Fatalf("explicit overwrite failed: %v\n%s", r.err, r.out)
	}
}

// Release candidates are ordered by their numeric identifiers: rc.10 is newer than rc.2.
func TestInstallShOrdersReleaseCandidatesNumerically(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bin")
	os.MkdirAll(dir, 0o755)
	installed := filepath.Join(dir, "af-ssh-helper")
	cases := []struct {
		have, install string
		ok            bool
	}{
		{"1.2.3-rc.10", "1.2.3-rc.2", false},
		{"1.2.3-rc.2", "1.2.3-rc.10", true},
		{"1.2.3-rc.1", "1.2.3", true},
		{"1.2.3", "1.2.3-rc.1", false},
		{"1.2.3-alpha", "1.2.3-alpha.1", true},
		{"1.2.3-alpha.1", "1.2.3-alpha", false},
		{"1.2.3-alpha.1", "1.2.3-beta", true},
		{"1.10.0", "1.9.0", false},
	}
	for _, c := range cases {
		f.version = c.install
		f.publish(f.priv)
		os.WriteFile(installed, []byte("#!/bin/sh\necho 'af-ssh-helper "+c.have+"'\n"), 0o755)
		r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_ALLOW_PRERELEASE=1")
		if (r.err == nil) != c.ok {
			t.Errorf("have %s, install %s: ok=%v, want %v\n%s", c.have, c.install, r.err == nil, c.ok, r.out)
		}
	}
}

// The version check and the replacement are one step: whichever install runs second must
// not leave the older helper behind.
func TestInstallShNewestWinsWhenInstallsRace(t *testing.T) {
	older, newer := newFixture(t), newFixture(t)
	older.version, newer.version = "1.0.0", "2.0.0"
	older.publish(older.priv)
	newer.publish(newer.priv)
	for round := 0; round < 25; round++ {
		dir := filepath.Join(t.TempDir(), "bin")
		done := make(chan shRun, 2)
		go func() {
			done <- runInstallSh(t, older, older.Channel, "AF_SSH_HELPER_DIR="+dir)
		}()
		go func() {
			done <- runInstallSh(t, newer, newer.Channel, "AF_SSH_HELPER_DIR="+dir)
		}()
		a, b := <-done, <-done
		got, _ := os.ReadFile(filepath.Join(dir, "af-ssh-helper"))
		if !bytes.Equal(got, newer.files["/ch/"+newer.platformName()]) {
			es, _ := os.ReadDir(dir)
			t.Fatalf("round %d: the newer helper is not installed\nthere: %q\nwant:  %q\nfiles: %v\nfirst: %v\n%s\nsecond: %v\n%s", round, got, newer.files["/ch/"+newer.platformName()], es, a.err, a.out, b.err, b.out)
		}
	}
}

// The documented command must run nothing when the download fails. The pipeline's exit status
// is sh's, which got an empty script, so the proof is what was installed and what curl said.
func TestInstallShOneLinerStopsOnAFailedDownload(t *testing.T) {
	needTool(t, "sh", "curl", "ssh-keygen")
	f := newFixture(t)
	n := f.redirectToHTTP() // the plain-http side serves a perfectly good installer
	home := t.TempDir()
	c := exec.Command("sh", "-c", oneliner(t, "sh", f.Channel))
	c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home, "CURL_CA_BUNDLE=" + f.caFile}
	out, _ := c.CombinedOutput()
	if !strings.Contains(string(out), "curl: (") || strings.Contains(string(out), "installing for") {
		t.Fatalf("the one-liner went through a redirect to http:\n%s", out)
	}
	if n.Load() != 0 {
		t.Errorf("the http side was requested %d times", n.Load())
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "af-ssh-helper")); err == nil {
		t.Error("something was installed")
	}
	// A missing installer (404) must not run an empty or partial script as a success.
	f.redirect = ""
	delete(f.files, "/ch/install.sh")
	c = exec.Command("sh", "-c", oneliner(t, "sh", f.Channel))
	c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home, "CURL_CA_BUNDLE=" + f.caFile}
	out, _ = c.CombinedOutput()
	if !strings.Contains(string(out), "curl: (22)") || strings.Contains(string(out), "installing for") {
		t.Fatalf("a 404 for the installer did not stop at curl:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local")); err == nil {
		t.Error("the one-liner wrote into HOME")
	}
	if es, _ := filepath.Glob(filepath.Join(home, "tmp.*")); len(es) > 0 {
		t.Errorf("the one-liner left its temp file: %v", es)
	}
}

// A lock is never taken over automatically, even from a dead owner: two waiters could each
// remove the lock the other had just recreated. The run stops and names the file to remove.
func TestInstallShNeverTakesOverALock(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bin")
	os.MkdirAll(dir, 0o755)
	lock := filepath.Join(dir, ".af-ssh-helper.lock")
	os.WriteFile(lock, []byte("999999\n"), 0o644) // no such process
	results := make(chan shRun, 2)
	for i := 0; i < 2; i++ {
		go func() {
			results <- runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "AF_SSH_HELPER_LOCK_WAIT=1")
		}()
	}
	for i := 0; i < 2; i++ {
		if r := <-results; r.err == nil || !strings.Contains(r.out, "held its lock") {
			t.Fatalf("a run went ahead of a lock it did not take:\n%s", r.out)
		}
	}
	if b, _ := os.ReadFile(lock); string(b) != "999999\n" {
		t.Errorf("the lock was changed or removed: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "af-ssh-helper")); err == nil {
		t.Error("something was installed")
	}
	os.Remove(lock) // what the message tells the user to do
	if r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir); r.err != nil {
		t.Fatalf("install after removing the lock failed: %v\n%s", r.err, r.out)
	}
	if _, err := os.Stat(lock); err == nil {
		t.Error("the finished install left its lock")
	}
}

// An install that is interrupted while it waits must leave the other install's lock alone.
func TestInstallShInterruptedWaiterKeepsTheLock(t *testing.T) {
	needTool(t, "sh", "curl", "ssh-keygen")
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bin")
	os.MkdirAll(dir, 0o755)
	lock := filepath.Join(dir, ".af-ssh-helper.lock")
	owner := fmt.Sprint(os.Getpid()) + "\n"
	os.WriteFile(lock, []byte(owner), 0o644)
	src, _ := os.ReadFile(filepath.Join("..", "install", "install.sh"))
	script, err := Stamp(string(src), f.pub, f.Channel)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh")
	c.Stdin = strings.NewReader(script)
	c.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "CURL_CA_BUNDLE=" + f.caFile,
		"AF_SSH_HELPER_DIR=" + dir, "AF_SSH_HELPER_LOCK_WAIT=60"}
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	// Give it time to reach the wait (it downloads and verifies first).
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(out.String(), "installed") && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		if strings.Contains(out.String(), "downloading af-ssh-helper_") {
			time.Sleep(1500 * time.Millisecond)
			break
		}
	}
	c.Process.Signal(syscall.SIGTERM)
	c.Wait()
	if b, _ := os.ReadFile(lock); string(b) != owner {
		t.Fatalf("the interrupted waiter removed the lock it never held (%q)\n%s", b, out.String())
	}
}

// A helper that fails, or prints something else, is not a helper of a known version, even when
// a version-looking string is in its output.
func TestInstallShRequiresAStrictVersionAnswer(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(t.TempDir(), "bin")
	os.MkdirAll(dir, 0o755)
	installed := filepath.Join(dir, "af-ssh-helper")
	for _, body := range []string{
		"#!/bin/sh\necho 'af-ssh-helper 9.9.9'\nexit 1\n",
		"#!/bin/sh\necho 'other-tool 9.9.9'\n",
		"#!/bin/sh\necho 'error: plugin 9.9.9 failed'\nexit 2\n",
	} {
		os.WriteFile(installed, []byte(body), 0o755)
		r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir)
		if r.err == nil || !strings.Contains(r.out, "cannot tell which version") {
			t.Errorf("helper %q counted as a known version:\n%s", body, r.out)
		}
	}
	os.WriteFile(installed, []byte("#!/bin/sh\necho 'af-ssh-helper 0.1.0 (linux/amd64)'\n"), 0o755)
	if r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir); r.err != nil {
		t.Fatalf("the documented output form was refused: %v\n%s", r.err, r.out)
	}
}

// The two lines the installer prints for a directory off the PATH are meant to be copied into a
// shell, so a directory name with shell syntax in it must come back as that name: nothing
// expands, nothing runs, and the file is found. One name holds a space, both kinds of quote, a
// dollar sign, a command substitution, a backtick and a backslash; the other ends in a newline,
// which a command substitution in the quoting would silently drop.
func TestInstallShPathLinesSurviveAHostileDirectoryName(t *testing.T) {
	for name, leaf := range map[string]string{
		"syntax": "a b 'q' \"d\" $HOME $(touch pwned) `touch pwned2` back\\slash",
		// Japanese, an ideographic space and typographic quotes are ordinary names.
		"unicode": "\u30e6\u30fc\u30b6\u30fc\u3000\u592a\u90ce \u2019x\u201c\u201d",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			dir := filepath.Join(t.TempDir(), leaf, "bin")
			r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir)
			if r.err != nil {
				t.Fatalf("install failed: %v\n%s", r.err, r.out)
			}
			_, rest, ok := strings.Cut(r.out, "  export PATH=")
			export, _, ok2 := strings.Cut(rest, ":\"$PATH\"")
			_, nextRest, ok3 := strings.Cut(r.out, "Next: sign in this computer\n\n  ")
			next, _, ok4 := strings.Cut(nextRest, " login <URL of your Agent Fleet>")
			if !ok || !ok2 || !ok3 || !ok4 {
				t.Fatalf("no export line or Next line:\n%s", r.out)
			}
			// What a member would paste, run in an empty directory where a command that ran
			// would leave a file.
			script := "export PATH=" + export + ":\"$PATH\"\np=$PATH\nprintf '[%s]\\n' \"${p%%:*}\"\n" + next + " version\n"
			cwd := t.TempDir()
			c := exec.Command("sh", "-c", script)
			c.Dir = cwd
			c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("the printed lines did not run: %v\n%s\nscript:\n%s", err, out, script)
			}
			want := "[" + dir + "]\naf-ssh-helper "
			if !strings.HasPrefix(string(out), want) {
				t.Errorf("the lines did not give back the directory and a helper that runs:\n%q\nwant prefix %q\nscript:\n%s", out, want, script)
			}
			for _, marker := range []string{"pwned", "pwned2"} {
				if _, err := os.Stat(filepath.Join(cwd, marker)); err == nil {
					t.Errorf("a command in the directory name ran (%s)", marker)
				}
			}
		})
	}
}

// A folder name that would not stay on one line, or would change what is read, gets no command to
// paste: the reason instead. The install itself is done all the same.
func TestInstallShPrintsNoCommandForAFolderThatCannotBePasted(t *testing.T) {
	for name, leaf := range map[string]string{
		"newline":          "a\nrm -rf ~\nb",
		"trailing newline": "ends in a newline\n",
		"escape":           "a\x1b[31mb",
		"c1 control":       "a\u009bb",
		"direction mark":   "a\u202eb",
		"line separator":   "a\u2028b",
		"arabic mark":      "a\u061cb",
		"word joiner":      "a\u2060b",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			dir := filepath.Join(t.TempDir(), leaf)
			r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir)
			if r.err != nil {
				t.Fatalf("install failed: %v\n%s", r.err, r.out)
			}
			if _, err := os.Stat(filepath.Join(dir, "af-ssh-helper")); err != nil {
				t.Fatalf("not installed: %v", err)
			}
			checkNoCommandShown(t, r.out)
		})
	}
}

func checkNoCommandShown(t *testing.T, out string) {
	t.Helper()
	if !strings.Contains(out, "No command is shown: the folder name holds a character that cannot be pasted.") {
		t.Errorf("no reason:\n%q", out)
	}
	for _, c := range []string{"\x1b", "\u009b", "\u061c", "\u202e", "\u2028", "\u2060", "\U000e0001"} {
		if strings.Contains(out, c) {
			t.Errorf("%q reaches the terminal:\n%q", c, out)
		}
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) == "rm -rf ~" || strings.HasPrefix(l, "  export ") || strings.HasPrefix(l, "  '") ||
			strings.HasPrefix(l, "  & '") || strings.HasPrefix(l, "  $env:") || strings.HasPrefix(l, "  [Environment]") {
			t.Errorf("a line to paste, or a line made by the name: %q\n%q", l, out)
		}
	}
}

// The other install's path is shown as well, and it is the PATH's, not this run's.
func TestInstallShShowsAnotherInstallsPathOnOneLine(t *testing.T) {
	f := newFixture(t)
	older, dir := filepath.Join(t.TempDir(), "old\x1b[31m\nrm -rf ~\n"), filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(older, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(older, "af-ssh-helper"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "PATH="+older+":"+dir+":"+os.Getenv("PATH"))
	if r.err != nil {
		t.Fatalf("install failed: %v\n%s", r.err, r.out)
	}
	if strings.ContainsRune(r.out, 0x1b) || strings.Contains(r.out, "\nrm -rf ~\n") {
		t.Errorf("the other path is shown as it is:\n%q", r.out)
	}
	if !strings.Contains(r.out, "\n  '"+dir+"/af-ssh-helper' login <URL of your Agent Fleet>\n") {
		t.Errorf("the command for this install is gone:\n%q", r.out)
	}
}

// An older install earlier on the PATH would run for the bare name, although the new folder is on
// the PATH too.
func TestInstallShNamesTheFileWhenAnotherComesFirstOnThePath(t *testing.T) {
	f := newFixture(t)
	older, dir := t.TempDir(), filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(filepath.Join(older, "af-ssh-helper"), []byte("#!/bin/sh\necho 'af-ssh-helper 1.0.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_DIR="+dir, "PATH="+older+":"+dir+":"+os.Getenv("PATH"))
	if r.err != nil {
		t.Fatalf("install failed: %v\n%s", r.err, r.out)
	}
	for _, want := range []string{
		"\nAnother af-ssh-helper comes first on your PATH: " + older + "/af-ssh-helper\n",
		"\nNext: sign in this computer\n\n  '" + dir + "/af-ssh-helper' login <URL of your Agent Fleet>\n\n",
	} {
		if !strings.Contains(r.out, want) {
			t.Errorf("output lacks %q:\n%s", want, r.out)
		}
	}
	if strings.Contains(r.out, "  af-ssh-helper login") {
		t.Errorf("the next step would run the older install:\n%s", r.out)
	}
}

// unshowableRunes is every control, format and line or paragraph separator character. NUL is left
// out: no file name or argument can hold it.
func unshowableRunes() []rune {
	var out []rune
	for _, t := range []*unicode.RangeTable{unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp} {
		for _, r := range t.R16 {
			for c := rune(r.Lo); c <= rune(r.Hi); c += rune(r.Stride) {
				if c != 0 {
					out = append(out, c)
				}
			}
		}
		for _, r := range t.R32 {
			for c := rune(r.Lo); c <= rune(r.Hi); c += rune(r.Stride) {
				out = append(out, c)
			}
		}
	}
	return out
}

// install.sh lists those characters by their bytes; a slip in the list shows here.
func TestInstallShRefusesEveryControlAndFormatCharacter(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "install", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(src), "\npasteable() {\n")
	body, _, ok2 := strings.Cut(rest, "\n}\n")
	if !ok || !ok2 {
		t.Fatal("pasteable was not found in install.sh")
	}
	script := "pasteable() {\n" + body + "\n}\n" + `want=$1; shift
i=0
for s; do
  i=$((i + 1))
  if pasteable "$s"; then got=pass; else got=refuse; fi
  [ "$got" = "$want" ] || echo "argument $i: $got"
done
echo "done $i"`
	check := func(want string, args []string) {
		t.Helper()
		out, err := exec.Command("sh", append([]string{"-c", script, "sh", want}, args...)...).CombinedOutput()
		if err != nil || string(out) != fmt.Sprintf("done %d\n", len(args)) {
			t.Errorf("want %s for all %d: %v\n%s", want, len(args), err, out)
		}
	}
	var refused []string
	for _, r := range unshowableRunes() {
		refused = append(refused, "a"+string(r)+"b")
	}
	check("refuse", refused)
	// Neighbours of the listed ranges and ordinary names.
	check("pass", []string{"a b 'q'", "\u00a0", "\u00ac", "\u00ae", "\u061b", "\u061d", "\u2027", "\u202f", "\u205f", "\u3000", "\u2019",
		"\u30e6\u30fc\u30b6\u30fc", "\uff01", "\U0001f600", "\U0001d172", "\U0001d17b"})
}
