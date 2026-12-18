package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGH stands in for the gh CLI over a directory of "releases" (one directory per tag).
// GH_FAIL_VIEW makes every lookup fail like an outage; GH_FAIL_UPLOAD=N makes the Nth upload
// fail after deleting the files it was about to replace, which is what --clobber does when it
// is interrupted.
const fakeGH = `#!/bin/sh
S=$GH_STATE
cmd="$1 $2"; shift 2
case "$cmd" in
  "release view")
    tag=$1
    case "$*" in *assets*) ls "$S/$tag" | grep -v '^\.'; exit 0 ;; esac
    if [ -n "${GH_FAIL_VIEW:-}" ]; then echo "HTTP 502: Bad Gateway" >&2; exit 1; fi
    [ -d "$S/$tag" ] || { echo "release not found" >&2; exit 1; }
    if [ -f "$S/$tag/.draft" ]; then echo true; else echo false; fi ;;
  "release download")
    tag=$1; shift; dir=; pat=
    while [ $# -gt 0 ]; do case $1 in --dir) dir=$2; shift ;; --pattern) pat=$2; shift ;; esac; shift; done
    if [ -n "$pat" ]; then cp "$S/$tag/$pat" "$dir"/; else cp "$S/$tag"/* "$dir"/; fi ;;
  "release create")
    tag=$1; shift; mkdir -p "$S/$tag"
    for a in "$@"; do if [ -f "$a" ]; then cp "$a" "$S/$tag/"; fi; done ;;
  "release list")
    if [ -n "${GH_LIST_PAD:-}" ]; then i=0; while [ $i -lt "$GH_LIST_PAD" ]; do echo "other-$i"; i=$((i+1)); done; fi
    for d in "$S"/*/; do t=$(basename "$d"); if [ ! -f "$d/.draft" ]; then echo "$t"; fi; done ;;
  "release upload")
    tag=$1; shift
    n=$(cat "$S/.uploads" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" >"$S/.uploads"
    for a in "$@"; do if [ -f "$a" ]; then rm -f "$S/$tag/$(basename "$a")"; fi; done
    if [ "$n" = "${GH_FAIL_UPLOAD:-0}" ]; then echo "upload interrupted" >&2; exit 1; fi
    for a in "$@"; do if [ -f "$a" ]; then cp "$a" "$S/$tag/"; fi; done ;;
  *) echo "fake gh: unexpected $cmd" >&2; exit 2 ;;
esac
`

type publishEnv struct {
	t       *testing.T
	tool    string
	state   string
	bin     string
	priv    ed25519.PrivateKey
	pubB64  string
	baseURL string
}

func newPublishEnv(t *testing.T) *publishEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("publish.sh runs on the Linux runner")
	}
	needTool(t, "sh", "go")
	e := &publishEnv{t: t, baseURL: "https://github.com/example/repo/releases/download"}
	var pub ed25519.PublicKey
	e.priv, pub = newKey(t)
	e.pubB64 = base64.StdEncoding.EncodeToString(pub)
	e.tool = filepath.Join(t.TempDir(), "release")
	if out, err := exec.Command("go", "build", "-o", e.tool, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	e.state = t.TempDir()
	e.bin = t.TempDir()
	os.WriteFile(filepath.Join(e.bin, "gh"), []byte(fakeGH), 0o755)
	return e
}

// dist builds a signed release directory for version, with this checkout's installers stamped
// the way package.sh does.
func (e *publishEnv) dist(version string) string {
	e.t.Helper()
	dir := fakeFiles(e.t, version)
	m, err := BuildManifest(dir, version, e.baseURL+"/ssh-helper-v"+version, testReleased)
	if err != nil {
		e.t.Fatal(err)
	}
	mb, _ := m.Marshal()
	os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644)
	os.WriteFile(filepath.Join(dir, "manifest.json.sig"), []byte(SignManifest(e.priv, mb)+"\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "manifest.json.sshsig"), SignSSH(e.priv, mb), 0o644)
	os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte("sums\n"), 0o644)
	pub := e.priv.Public().(ed25519.PublicKey)
	for _, n := range []string{"install.sh", "install.ps1"} {
		src, _ := os.ReadFile(filepath.Join("..", "install", n))
		st, err := Stamp(string(src), pub, e.baseURL+"/ssh-helper-channel")
		if err != nil {
			e.t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, n), []byte(st), 0o644)
	}
	return dir
}

func (e *publishEnv) publish(version, dist string, env ...string) (string, error) {
	c := exec.Command("sh", "publish.sh")
	c.Env = append(os.Environ(), "PATH="+e.bin+":"+os.Getenv("PATH"), "GH_STATE="+e.state, "RELEASE="+e.tool,
		"DIST="+dist, "VERSION="+version, "PUBKEY="+e.pubB64, "TAG=ssh-helper-v"+version,
		"RELEASES_URL="+e.baseURL, "GITHUB_SHA=abc", "WORK="+e.t.TempDir())
	c.Env = append(c.Env, env...)
	out, err := c.CombinedOutput()
	return string(out), err
}

func (e *publishEnv) channelFile(name string) []byte {
	b, _ := os.ReadFile(filepath.Join(e.state, "ssh-helper-channel", name))
	return b
}

// channelVerifies is true when the channel holds a manifest and a signature that match.
func (e *publishEnv) channelVerifies() bool {
	pub, _ := ParsePublic(e.pubB64)
	m, s := e.channelFile("manifest.json"), e.channelFile("manifest.json.sig")
	return len(m) > 0 && VerifyManifest(pub, m, string(s)) == nil
}

func TestPublishFreshAndForward(t *testing.T) {
	e := newPublishEnv(t)
	d1 := e.dist("1.0.0")
	if out, err := e.publish("1.0.0", d1); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !e.channelVerifies() || !bytes.Contains(e.channelFile("manifest.json"), []byte(`"version":"1.0.0"`)) {
		t.Fatal("channel does not hold 1.0.0")
	}
	if out, err := e.publish("1.1.0", e.dist("1.1.0")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !bytes.Contains(e.channelFile("manifest.json"), []byte(`"version":"1.1.0"`)) {
		t.Fatal("channel did not move to 1.1.0")
	}
}

func TestPublishOldTagDoesNotRollBackTheChannel(t *testing.T) {
	e := newPublishEnv(t)
	e.publish("1.1.0", e.dist("1.1.0"))
	out, err := e.publish("1.0.0", e.dist("1.0.0"))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !bytes.Contains(e.channelFile("manifest.json"), []byte(`"version":"1.1.0"`)) {
		t.Fatalf("an older tag rolled the channel back:\n%s", out)
	}
}

func TestPublishRefusesWhenTheLookupFails(t *testing.T) {
	e := newPublishEnv(t)
	e.publish("1.1.0", e.dist("1.1.0"))
	// During an outage the channel cannot be read, and the tag's release cannot be looked up
	// either: nothing may be created or replaced on the strength of "not found".
	before := e.channelFile("manifest.json")
	out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_FAIL_VIEW=1")
	if err == nil {
		t.Fatalf("publish went ahead during an outage:\n%s", out)
	}
	if !bytes.Equal(before, e.channelFile("manifest.json")) {
		t.Error("the channel changed")
	}
	if _, err := os.Stat(filepath.Join(e.state, "ssh-helper-v1.0.0")); err == nil {
		t.Error("a release was created")
	}
}

// A stop between the deletion of the old signature and the upload of the new one (what an
// interrupted --clobber leaves) is finished by running the same job again.
func TestPublishResumesAfterAnInterruptedChannelUpload(t *testing.T) {
	e := newPublishEnv(t)
	e.publish("1.0.0", e.dist("1.0.0")) // uploads 1-3
	d2 := e.dist("1.1.0")
	if out, err := e.publish("1.1.0", d2, "GH_FAIL_UPLOAD=4"); err == nil {
		t.Fatalf("expected the interrupted upload to fail:\n%s", out)
	}
	if e.channelVerifies() {
		t.Fatal("setup: the channel should be half-replaced")
	}
	out, err := e.publish("1.1.0", e.dist("1.1.0")) // a fresh build of the same tag: different `released`
	if err != nil {
		t.Fatalf("re-run failed: %v\n%s", err, out)
	}
	if !e.channelVerifies() || !bytes.Contains(e.channelFile("manifest.json"), []byte(`"version":"1.1.0"`)) {
		t.Fatalf("channel not completed:\n%s", out)
	}
	// The channel carries the published release's manifest, not the re-run's own build.
	published, _ := os.ReadFile(filepath.Join(e.state, "ssh-helper-v1.1.0", "manifest.json"))
	if !bytes.Equal(published, e.channelFile("manifest.json")) {
		t.Error("the channel manifest differs from the published release's")
	}
}

func TestPublishNeverReusesInstallersFromAnExistingRelease(t *testing.T) {
	e := newPublishEnv(t)
	d := e.dist("1.0.0")
	e.publish("1.0.0", d)
	// Someone replaced the installer in the published release; it is not covered by the
	// manifest, so verification cannot see it.
	evil := filepath.Join(e.state, "ssh-helper-v1.0.0", "install.sh")
	os.WriteFile(evil, []byte("#!/bin/sh\necho pwned\n"), 0o644)
	if out, err := e.publish("1.0.0", d); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := e.channelFile("install.sh")
	want, _ := os.ReadFile(filepath.Join(d, "install.sh"))
	if !bytes.Equal(got, want) || strings.Contains(string(got), "pwned") {
		t.Error("the channel's installer came from the existing release")
	}
}

func TestPublishRefusesAnExistingReleaseThatIsNotThisTags(t *testing.T) {
	e := newPublishEnv(t)
	// The tag's release holds a validly signed manifest of another version.
	other := e.dist("1.0.0")
	e.publish("1.0.0", other)
	os.MkdirAll(filepath.Join(e.state, "ssh-helper-v2.0.0"), 0o755)
	if err := exec.Command("sh", "-c", "cp "+other+"/* "+filepath.Join(e.state, "ssh-helper-v2.0.0")).Run(); err != nil {
		t.Fatal(err)
	}
	if out, err := e.publish("2.0.0", e.dist("2.0.0")); err == nil {
		t.Fatalf("a manifest of another version was reused:\n%s", out)
	}
	if !bytes.Contains(e.channelFile("manifest.json"), []byte(`"version":"1.0.0"`)) {
		t.Error("the channel moved")
	}
}

func TestPublishRefusesADraft(t *testing.T) {
	e := newPublishEnv(t)
	os.MkdirAll(filepath.Join(e.state, "ssh-helper-v1.0.0"), 0o755)
	os.WriteFile(filepath.Join(e.state, "ssh-helper-v1.0.0", ".draft"), nil, 0o644)
	if out, err := e.publish("1.0.0", e.dist("1.0.0")); err == nil || !strings.Contains(out, "draft") {
		t.Fatalf("a draft was reused:\n%s", out)
	}
}

// A per-version release that was recalled after publishing is gone from the list, but the
// channel still serves its manifest: an older tag run later must not replace it.
func TestPublishChannelVersionIsAFloor(t *testing.T) {
	e := newPublishEnv(t)
	e.publish("1.1.0", e.dist("1.1.0"))
	os.RemoveAll(filepath.Join(e.state, "ssh-helper-v1.1.0"))
	out, err := e.publish("1.0.0", e.dist("1.0.0"))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !bytes.Contains(e.channelFile("manifest.json"), []byte(`"version":"1.1.0"`)) {
		t.Fatalf("a recalled release let an older tag roll the channel back:\n%s", out)
	}
}

func TestPublishStopsWhenTheListIsCutOff(t *testing.T) {
	e := newPublishEnv(t)
	e.publish("1.0.0", e.dist("1.0.0"))
	before := e.channelFile("manifest.json")
	out, err := e.publish("1.1.0", e.dist("1.1.0"), "GH_LIST_PAD=1000")
	if err == nil || !strings.Contains(out, "limit") {
		t.Fatalf("a full list was trusted:\n%s", out)
	}
	if !bytes.Equal(before, e.channelFile("manifest.json")) {
		t.Error("the channel changed")
	}
}
