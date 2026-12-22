package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeGH stands in for the gh CLI over a directory of "releases" (one directory per tag) of
// the distribution repository GH_EXPECT_REPO. It models what the publish script has to respect:
//   - every release command must carry --repo GH_EXPECT_REPO (a bare one would hit the
//     repository the workflow runs in), and `--verify-tag` fails because no tag exists there;
//   - `releases/latest` is the file .latest: a stable release created without --latest=false
//     takes it over, as GitHub does by default. GH_LATEST_MOVES=1 moves it to the new tag on
//     every create whatever the flags say (a GitHub rule that changed), which is what the
//     script's own check has to catch;
//   - what each create was given is kept in .meta/<tag>.
//
// GH_PRODUCT_MEANWHILE=<tag> makes every create also publish that product release as the
// latest, the way a publish-dist run of the product would meanwhile. GH_SIGNAL_ON_UPLOAD=<sig>
// has every upload signal the script (its parent) and then linger, the way a cancelled run is
// stopped. GH_LATEST_GONE_AFTER=1 makes every read of the latest release after the first fail.
// GH_FAIL_VIEW makes every lookup fail like an outage; GH_FAIL_UPLOAD=N makes the Nth upload
// fail (with status 7) after deleting the files it was about to replace, which is what
// --clobber does when it is interrupted.
const fakeGH = `#!/bin/sh
S=$GH_STATE
repo=; n=$#
while [ $n -gt 0 ]; do
  a=$1; shift; n=$((n-1))
  if [ "$a" = --repo ]; then repo=$1; shift; n=$((n-1)); else set -- "$@" "$a"; fi
done
echo "$repo $*" >>"$S/.calls"
if [ "$1" = api ]; then
  case "$2" in
    "repos/$GH_EXPECT_REPO/releases/latest")
      [ -f "$S/.latest" ] || { echo "HTTP 404: Not Found" >&2; exit 1; }
      r=$(cat "$S/.latest-reads" 2>/dev/null || echo 0); r=$((r+1)); echo "$r" >"$S/.latest-reads"
      if [ -n "${GH_LATEST_GONE_AFTER:-}" ] && [ "$r" -gt 1 ]; then echo "HTTP 502: Bad Gateway" >&2; exit 1; fi
      cat "$S/.latest" ;;
    "repos/$GH_EXPECT_REPO") echo "${GH_DEFAULT_BRANCH:-main}" ;;
    *) echo "fake gh: api call outside $GH_EXPECT_REPO: $2" >&2; exit 2 ;;
  esac
  exit 0
fi
[ "$repo" = "$GH_EXPECT_REPO" ] || { echo "fake gh: '$1 $2' aimed at '$repo', not $GH_EXPECT_REPO" >&2; exit 2; }
cmd="$1 $2"; shift 2
case "$cmd" in
  "release view")
    tag=$1
    case "$*" in *assets*) ls "$S/$tag" | grep -v '^\.' || true; exit 0 ;; esac
    if [ -n "${GH_FAIL_VIEW:-}" ]; then echo "HTTP 502: Bad Gateway" >&2; exit 1; fi
    [ -d "$S/$tag" ] || { echo "release not found" >&2; exit 1; }
    if [ -f "$S/$tag/.draft" ]; then echo true; else echo false; fi ;;
  "release download")
    tag=$1; shift; dir=; pat=
    while [ $# -gt 0 ]; do case $1 in --dir) dir=$2; shift ;; --pattern) pat=$2; shift ;; esac; shift; done
    if [ -n "$pat" ]; then cp "$S/$tag/$pat" "$dir"/; else cp "$S/$tag"/* "$dir"/; fi ;;
  "release create")
    tag=$1; shift; latest=true; pre=false; target=
    for a in "$@"; do
      case "$a" in --verify-tag) echo "tag $tag not found in $GH_EXPECT_REPO" >&2; exit 1 ;; esac
    done
    mkdir -p "$S/.meta" "$S/$tag"
    while [ $# -gt 0 ]; do
      case $1 in
        --latest=false) latest=false ;;
        --prerelease) pre=true ;;
        --target) target=$2; shift ;;
        --title) shift ;;
        --notes) printf '%s\n' "$2" >"$S/.meta/$tag.notes"; shift ;;
        -*) ;;
        *) [ -f "$1" ] && cp "$1" "$S/$tag/" ;;
      esac
      shift
    done
    printf 'latest=%s\nprerelease=%s\ntarget=%s\n' "$latest" "$pre" "$target" >"$S/.meta/$tag"
    if [ -n "${GH_PRODUCT_MEANWHILE:-}" ]; then echo "$GH_PRODUCT_MEANWHILE" >"$S/.latest"; fi
    if [ -n "${GH_LATEST_MOVES:-}" ] || { [ "$latest" = true ] && [ "$pre" = false ]; }; then echo "$tag" >"$S/.latest"; fi ;;
  "release list")
    if [ -n "${GH_LIST_PAD:-}" ]; then i=0; while [ $i -lt "$GH_LIST_PAD" ]; do echo "other-$i"; i=$((i+1)); done; fi
    for d in "$S"/*/; do t=$(basename "$d"); if [ ! -f "$d/.draft" ]; then echo "$t"; fi; done ;;
  "release upload")
    tag=$1; shift
    n=$(cat "$S/.uploads" 2>/dev/null || echo 0); n=$((n+1)); echo "$n" >"$S/.uploads"
    for a in "$@"; do if [ -f "$a" ]; then rm -f "$S/$tag/$(basename "$a")"; fi; done
    if [ "$n" = "${GH_FAIL_UPLOAD:-0}" ]; then echo "upload interrupted" >&2; exit 7; fi
    if [ -n "${GH_SIGNAL_ON_UPLOAD:-}" ]; then kill -"$GH_SIGNAL_ON_UPLOAD" "$PPID"; sleep 1; fi
    for a in "$@"; do if [ -f "$a" ]; then cp "$a" "$S/$tag/"; fi; done ;;
  *) echo "fake gh: unexpected $cmd" >&2; exit 2 ;;
esac
`

// testDistRepo is the distribution repository the fake gh serves; testProductLatest is the
// product release that is its "Latest" at the start of every test.
const (
	testDistRepo      = "example/dist"
	testProductLatest = "v0.58.0"
)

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
	e := &publishEnv{t: t, baseURL: "https://github.com/" + testDistRepo + "/releases/download"}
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
	// The distribution repository already holds the product's releases, the way the real one
	// does: they are in the release list and one of them is the latest.
	for _, d := range []string{testProductLatest, "v0.57.0", "rootfs-0.50.0"} {
		os.MkdirAll(filepath.Join(e.state, d), 0o755)
	}
	e.setLatest(testProductLatest)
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
		"RELEASES_URL="+e.baseURL, "DIST_REPO="+testDistRepo, "GH_TOKEN=dummy", "GH_EXPECT_REPO="+testDistRepo,
		"WORK="+e.t.TempDir())
	c.Env = append(c.Env, env...)
	out, err := c.CombinedOutput()
	return string(out), err
}

func (e *publishEnv) setLatest(tag string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.state, ".latest"), []byte(tag+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// latest is what the fake serves as the distribution repository's latest release.
func (e *publishEnv) latest() string {
	b, _ := os.ReadFile(filepath.Join(e.state, ".latest"))
	return strings.TrimSpace(string(b))
}

// meta is what the create of a release was given: latest=, prerelease=, target=.
func (e *publishEnv) meta(tag string) string {
	b, err := os.ReadFile(filepath.Join(e.state, ".meta", tag))
	if err != nil {
		e.t.Fatalf("release %s was never created: %v", tag, err)
	}
	return string(b)
}

// notes is the text a release was created with.
func (e *publishEnv) notes(tag string) string {
	b, err := os.ReadFile(filepath.Join(e.state, ".meta", tag+".notes"))
	if err != nil {
		e.t.Fatalf("release %s was created with no notes: %v", tag, err)
	}
	return string(b)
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

// The per-version release carries the one line that warns against a downgrade (ADR 0152, addendum
// 2026-12-22); the channel's own release is not a version's notes and does not.
func TestPublishNotesWarnAgainstDowngradingWhileSeveralTenantsAreSignedIn(t *testing.T) {
	e := newPublishEnv(t)
	if out, err := e.publish("1.0.0", e.dist("1.0.0")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	n := e.notes("ssh-helper-v1.0.0")
	for _, want := range []string{"one device per tenant", "0.1.x", "several tenants are signed in", "unrevoked", "known_hosts"} {
		if !strings.Contains(n, want) {
			t.Errorf("the release notes lack %q:\n%s", want, n)
		}
	}
	if strings.Count(strings.TrimSpace(n), "\n") != 0 {
		t.Errorf("the notes are more than one line:\n%s", n)
	}
	for _, r := range n {
		if r > 126 {
			t.Fatalf("the notes are not plain ASCII: %q", r)
		}
	}
	if strings.Contains(e.notes("ssh-helper-channel"), "0.1.x") {
		t.Error("the channel's release carries the downgrade note")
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

// The licence notices of the Go modules the binaries link (#6679) are a sibling asset of the binaries
// named af-ssh-helper_<version>_NOTICES.txt, which build.sh writes: publish.sh takes everything
// named af-ssh-helper_* and must carry it into the release of its tag, unchanged, without it
// reaching the manifest or the channel.
func TestPublishCarriesTheNoticesFile(t *testing.T) {
	e := newPublishEnv(t)
	d := e.dist("1.0.0")
	notices := []byte("af-ssh-helper 1.0.0\n\nthird-party notices\n")
	if err := os.WriteFile(filepath.Join(d, "af-ssh-helper_1.0.0_NOTICES.txt"), notices, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := e.publish("1.0.0", d); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(e.state, "ssh-helper-v1.0.0", "af-ssh-helper_1.0.0_NOTICES.txt"))
	if err != nil {
		t.Fatalf("the notices file is not in the release: %v", err)
	}
	if !bytes.Equal(got, notices) {
		t.Errorf("the published notices differ: %q", got)
	}
	if bytes.Contains(e.channelFile("manifest.json"), []byte("NOTICES")) {
		t.Error("the manifest lists the notices file")
	}
	if !e.channelVerifies() {
		t.Error("the channel does not verify")
	}
	// A re-run of a published tag still verifies: the extra file is not part of the signed set.
	if out, err := e.publish("1.0.0", d); err != nil {
		t.Fatalf("re-run: %v\n%s", err, out)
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
	out, err := e.publish("1.0.0", e.dist("1.0.0"))
	if err == nil || !strings.Contains(out, "draft") {
		t.Fatalf("a draft was reused:\n%s", out)
	}
	// The way out is to delete the draft and run again. Publishing it by hand gets GitHub's
	// default for "latest", which is the helper taking the product's place.
	if !strings.Contains(out, "gh release delete ssh-helper-v1.0.0 --repo "+testDistRepo+" --yes") ||
		!strings.Contains(out, "Do not publish it by hand") || strings.Contains(out, "publish or delete") {
		t.Errorf("the guidance does not say to delete the draft and run again:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(e.state, "ssh-helper-channel")); err == nil {
		t.Error("the channel was created next to a draft")
	}
}

// A draft channel would be taken for the existing release and get the files while the install
// URL stays a 404: refused before anything is created, with the way out.
func TestPublishRefusesADraftChannel(t *testing.T) {
	e := newPublishEnv(t)
	ch := filepath.Join(e.state, "ssh-helper-channel")
	os.MkdirAll(ch, 0o755)
	os.WriteFile(filepath.Join(ch, ".draft"), nil, 0o644)
	os.WriteFile(filepath.Join(ch, "install.sh"), []byte("old\n"), 0o644)
	out, err := e.publish("1.0.0", e.dist("1.0.0"))
	if err == nil {
		t.Fatalf("published next to a draft channel:\n%s", out)
	}
	if !strings.Contains(out, "gh release delete ssh-helper-channel --repo "+testDistRepo+" --yes") ||
		!strings.Contains(out, "Do not publish it by hand") {
		t.Errorf("the guidance does not say to delete the draft channel:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(e.state, "ssh-helper-v1.0.0")); err == nil {
		t.Error("the version's release was created before the draft channel was refused")
	}
	if got, _ := os.ReadFile(filepath.Join(ch, "install.sh")); string(got) != "old\n" {
		t.Error("the draft channel got files")
	}
	// A release candidate never touches the channel, so a draft one is not its business.
	if out, err := e.publish("1.1.0-rc.1", e.dist("1.1.0-rc.1")); err != nil {
		t.Errorf("a release candidate was refused for a draft channel: %v\n%s", err, out)
	}
}

// An empty published channel is what an interrupted first upload leaves; running the job again
// finishes it.
func TestPublishResumesAnEmptyChannel(t *testing.T) {
	e := newPublishEnv(t)
	if out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_FAIL_UPLOAD=1"); err == nil {
		t.Fatalf("expected the interrupted upload to fail:\n%s", out)
	}
	if e.channelVerifies() {
		t.Fatal("setup: the channel should be empty")
	}
	if _, err := os.Stat(filepath.Join(e.state, "ssh-helper-channel")); err != nil {
		t.Fatal("setup: the channel release should exist")
	}
	if out, err := e.publish("1.0.0", e.dist("1.0.0")); err != nil {
		t.Fatalf("re-run failed: %v\n%s", err, out)
	}
	if !e.channelVerifies() || !bytes.Contains(e.channelFile("manifest.json"), []byte(`"version":"1.0.0"`)) {
		t.Fatal("the channel was not completed")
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

// Both helper releases are created in the distribution repository, on its default branch, and
// never as its latest release, which stays the product's.
func TestPublishNeverBecomesTheDistLatest(t *testing.T) {
	e := newPublishEnv(t)
	for _, v := range []string{"1.0.0", "1.1.0"} {
		if out, err := e.publish(v, e.dist(v)); err != nil {
			t.Fatalf("%s: %v\n%s", v, err, out)
		}
		if got := e.latest(); got != testProductLatest {
			t.Fatalf("after %s the latest release is %q", v, got)
		}
	}
	for _, tag := range []string{"ssh-helper-v1.0.0", "ssh-helper-v1.1.0", "ssh-helper-channel"} {
		m := e.meta(tag)
		if !strings.Contains(m, "latest=false\n") || !strings.Contains(m, "target=main\n") {
			t.Errorf("%s was created with:\n%s", tag, m)
		}
	}
	if m := e.meta("ssh-helper-v1.0.0"); !strings.Contains(m, "prerelease=false") {
		t.Errorf("a stable version was created as a pre-release:\n%s", m)
	}
	if m := e.meta("ssh-helper-channel"); !strings.Contains(m, "prerelease=true") {
		t.Errorf("the channel was created as a stable release:\n%s", m)
	}
}

func TestPublishCreatesTheTagOnTheDistDefaultBranch(t *testing.T) {
	e := newPublishEnv(t)
	out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_DEFAULT_BRANCH=trunk")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, tag := range []string{"ssh-helper-v1.0.0", "ssh-helper-channel"} {
		if m := e.meta(tag); !strings.Contains(m, "target=trunk\n") {
			t.Errorf("%s was not created on the default branch:\n%s", tag, m)
		}
	}
}

func TestPublishReleaseCandidateIsAPreReleaseAndLeavesTheLatestAlone(t *testing.T) {
	e := newPublishEnv(t)
	if out, err := e.publish("1.1.0-rc.1", e.dist("1.1.0-rc.1")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if m := e.meta("ssh-helper-v1.1.0-rc.1"); !strings.Contains(m, "prerelease=true") || !strings.Contains(m, "latest=false") {
		t.Errorf("the candidate was created with:\n%s", m)
	}
	if got := e.latest(); got != testProductLatest {
		t.Errorf("the latest release is %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.state, "ssh-helper-channel")); err == nil {
		t.Error("a release candidate created the channel")
	}
}

// Whatever moves the latest release during a run (a product release published meanwhile, a
// GitHub rule that changed, a create that forgot --latest=false) fails the run, on every way
// out of the script, not only on the one that ends with the channel.
func TestPublishFailsWhenTheDistLatestMoves(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(e *publishEnv)
		version string
	}{
		{"new stable version", func(e *publishEnv) {}, "1.0.0"},
		{"release candidate", func(e *publishEnv) {}, "1.0.0-rc.1"},
		{"older tag, channel left alone", func(e *publishEnv) { e.publish("1.1.0", e.dist("1.1.0")) }, "1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPublishEnv(t)
			tc.prepare(e)
			out, err := e.publish(tc.version, e.dist(tc.version), "GH_LATEST_MOVES=1")
			if err == nil {
				t.Fatalf("the run passed although the latest release moved:\n%s", out)
			}
			if !strings.Contains(out, "latest release") || !strings.Contains(out, "changed") {
				t.Errorf("the failure does not say what happened:\n%s", out)
			}
			// It was a helper release that took the place, so it says how to give it back.
			if !strings.Contains(out, "gh release edit "+testProductLatest+" --repo "+testDistRepo+" --latest") {
				t.Errorf("no way back is given:\n%s", out)
			}
			// Positive control: the fake did move it, so the failure above is the check's.
			if e.latest() == testProductLatest {
				t.Error("setup: the latest release never moved")
			}
		})
	}
}

// Nothing is written while the latest release is not a product release: that is a repository
// in a state this job did not leave it in, and it cannot tell a change of its own from one that
// was there.
func TestPublishRefusesBeforeWritingWhenTheDistLatestIsNotAProductRelease(t *testing.T) {
	for _, tc := range []struct{ name, latest string }{
		{"a helper release", "ssh-helper-v0.9.0"},
		{"a release candidate tag", "v0.59.0-rc.1"},
		{"no latest release at all", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPublishEnv(t)
			if tc.latest == "" {
				os.Remove(filepath.Join(e.state, ".latest"))
			} else {
				e.setLatest(tc.latest)
			}
			out, err := e.publish("1.0.0", e.dist("1.0.0"))
			if err == nil {
				t.Fatalf("published although the latest release is %q:\n%s", tc.latest, out)
			}
			for _, tag := range []string{"ssh-helper-v1.0.0", "ssh-helper-channel"} {
				if _, err := os.Stat(filepath.Join(e.state, tag)); err == nil {
					t.Errorf("%s was created", tag)
				}
			}
		})
	}
}

// A lookup of the latest release that fails is not "unchanged".
func TestPublishFailsWhenTheDistLatestCannotBeReadAfterwards(t *testing.T) {
	e := newPublishEnv(t)
	out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_LATEST_GONE_AFTER=1")
	if err == nil {
		t.Fatalf("the run passed without being able to check the latest release:\n%s", out)
	}
}

func TestPublishNeedsATokenAndNeverTouchesAnotherRepository(t *testing.T) {
	e := newPublishEnv(t)
	if out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_TOKEN="); err == nil {
		t.Fatalf("ran without a token:\n%s", out)
	}
	if out, err := e.publish("1.0.0", e.dist("1.0.0")); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(e.state, ".calls"))
	for _, l := range strings.Split(strings.TrimRight(string(calls), "\n"), "\n") {
		// A release command names the repository; an api call carries it in its path.
		if !strings.HasPrefix(l, testDistRepo+" release ") && !strings.HasPrefix(l, " api repos/"+testDistRepo) {
			t.Errorf("a gh call was not aimed at %s: %q", testDistRepo, l)
		}
	}
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// A product release that is published while this job runs (publish-dist of the product, a
// different group) moves the latest release legitimately. The run still fails, since it cannot
// tell that from its own doing, but it must not tell anyone to put the old product release
// back.
func TestPublishNamesAProductReleaseMeanwhileWithoutAWayBack(t *testing.T) {
	e := newPublishEnv(t)
	out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_PRODUCT_MEANWHILE=v0.59.0")
	if err == nil {
		t.Fatalf("the run passed although the latest release moved:\n%s", out)
	}
	if !strings.Contains(out, "v0.59.0") || !strings.Contains(out, "another product release") || !strings.Contains(out, "Run the job again") {
		t.Errorf("the failure does not say a product release did it:\n%s", out)
	}
	if strings.Contains(out, "gh release edit") {
		t.Errorf("a way back to the old product release is offered:\n%s", out)
	}
	if e.latest() != "v0.59.0" {
		t.Error("setup: the product release never became the latest")
	}
	// The job is safe to run again, and then finds the new product release as its start.
	if out, err := e.publish("1.0.0", e.dist("1.0.0")); err != nil {
		t.Fatalf("re-run failed: %v\n%s", err, out)
	}
	if e.latest() != "v0.59.0" {
		t.Errorf("the re-run moved the latest release to %q", e.latest())
	}
}

// What went wrong first is what the job reports, whatever the check finds or fails to find.
func TestPublishKeepsItsOwnExitStatus(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"the latest release cannot be read afterwards", []string{"GH_LATEST_GONE_AFTER=1"}, ""},
		{"the latest release moved", []string{"GH_LATEST_MOVES=1"}, "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPublishEnv(t)
			out, err := e.publish("1.0.0", e.dist("1.0.0"), append([]string{"GH_FAIL_UPLOAD=1"}, tc.env...)...)
			if got := exitCode(err); got != 7 {
				t.Errorf("exit status %d, want the failed upload's 7:\n%s", got, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output lacks %q:\n%s", tc.want, out)
			}
		})
	}
	// A run that did nothing wrong but cannot check fails too, with 1.
	e := newPublishEnv(t)
	out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_LATEST_GONE_AFTER=1")
	if got := exitCode(err); got != 1 {
		t.Errorf("exit status %d, want 1:\n%s", got, out)
	}
}

// A cancelled run (the runner sends SIGINT, then SIGTERM) makes the same comparison on its
// way out, and keeps the signal's status.
func TestPublishChecksTheLatestReleaseWhenCancelled(t *testing.T) {
	for sig, want := range map[string]int{"INT": 130, "TERM": 143, "HUP": 129} {
		t.Run(sig, func(t *testing.T) {
			e := newPublishEnv(t)
			out, err := e.publish("1.0.0", e.dist("1.0.0"), "GH_SIGNAL_ON_UPLOAD="+sig, "GH_LATEST_MOVES=1")
			if got := exitCode(err); got != want {
				t.Errorf("exit status %d, want %d:\n%s", got, want, out)
			}
			if !strings.Contains(out, "changed from") {
				t.Errorf("the cancelled run did not compare the latest release:\n%s", out)
			}
		})
	}
}
