package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// The fixture's wire format is written out here and shares nothing with the helper's constants.
const fixturePrefix = "af-ssh-helper-release/v1\n"

func fixtureName(version, goos, goarch string) string {
	n := "af-ssh-helper_" + version + "_" + goos + "_" + goarch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

// releaseServer serves a signed manifest and one binary the way the release pipeline will.
type releaseServer struct {
	srv      *httptest.Server
	priv     ed25519.PrivateKey
	pubB64   string
	version  string
	binary   []byte
	manifest releaseManifest
	// tamper hooks
	mutateManifest func(*releaseManifest)
	sigOverride    string
	serveBinary    []byte
	hits           map[string]int
}

func newReleaseServer(t *testing.T, version string, binary []byte) *releaseServer {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	r := &releaseServer{priv: priv, pubB64: base64.StdEncoding.EncodeToString(pub), version: version, binary: binary, hits: map[string]int{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/manifest.json", func(w http.ResponseWriter, req *http.Request) {
		r.hits["manifest"]++
		b := r.manifestBytes()
		_, _ = w.Write(b)
	})
	mux.HandleFunc("/manifest.json.sig", func(w http.ResponseWriter, req *http.Request) {
		sig := r.sigOverride
		if sig == "" {
			sig = base64.StdEncoding.EncodeToString(ed25519.Sign(r.priv, append([]byte(fixturePrefix), r.manifestBytes()...)))
		}
		_, _ = w.Write([]byte(sig + "\n"))
	})
	mux.HandleFunc("/bin", func(w http.ResponseWriter, req *http.Request) {
		r.hits["binary"]++
		b := r.binary
		if r.serveBinary != nil {
			b = r.serveBinary
		}
		_, _ = w.Write(b)
	})
	r.srv = httptest.NewTLSServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

func (r *releaseServer) manifestBytes() []byte {
	sum := sha256.Sum256(r.binary)
	m := releaseManifest{Version: r.version, Released: "2026-12-18T00:00:00Z", Files: []releaseFile{
		{OS: "linux", Arch: "amd64", Name: fixtureName(r.version, "linux", "amd64"), URL: r.srv.URL + "/bin", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(r.binary))},
		{OS: "windows", Arch: "amd64", Name: fixtureName(r.version, "windows", "amd64"), URL: r.srv.URL + "/bin", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(r.binary))},
	}}
	if r.mutateManifest != nil {
		r.mutateManifest(&m)
	}
	b, _ := json.Marshal(m)
	return b
}

func updateApp(t *testing.T, r *releaseServer) (*app, string) {
	t.Helper()
	a, _, _ := testApp(t, nil)
	a.releaseKey = r.pubB64
	a.updateURL = r.srv.URL + "/manifest.json"
	a.updateClient = r.srv.Client()
	a.startInfo, _ = os.Stat(a.exe)
	return a, a.exe
}

func TestUpdateReplacesTheBinaryAfterVerifying(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	if rc := a.runArgs("update"); rc != 0 {
		t.Fatalf("rc=%d stderr=%s", rc, a.stderr)
	}
	if got := readFile(t, exe); got != "new binary" {
		t.Fatalf("binary = %q", got)
	}
	if fi, _ := os.Stat(exe); fi.Mode().Perm()&0o111 == 0 {
		t.Error("the new binary is not executable")
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".af-ssh-helper-update-*"))
	if len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

func TestUpdateCheckOnlyReports(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	if rc := a.runArgs("update", "--check"); rc != 0 || !strings.Contains(a.out().String(), "1.2.0 is available") {
		t.Fatalf("rc=%d out=%s", rc, a.out())
	}
	if readFile(t, exe) != "old binary" || r.hits["binary"] != 0 {
		t.Fatal("--check downloaded or replaced something")
	}
}

func TestUpdateRefusesAVersionThatIsNotNewer(t *testing.T) {
	for _, v := range []string{"1.0.0", "0.9.0", "1.0.0-rc.1"} {
		r := newReleaseServer(t, v, []byte("other"))
		a, exe := updateApp(t, r)
		if rc := a.runArgs("update"); rc != 0 || !strings.Contains(a.out().String(), "up to date") {
			t.Errorf("%s: rc=%d out=%s", v, rc, a.out())
		}
		if readFile(t, exe) != "old binary" || r.hits["binary"] != 0 {
			t.Errorf("%s: a downgrade or a same-version install happened", v)
		}
	}
}

func TestUpdateRefusesABadSignature(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	// A signature by another key, the right key over another purpose, and garbage.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	for name, sig := range map[string]string{
		"other key":     base64.StdEncoding.EncodeToString(ed25519.Sign(other, append([]byte(fixturePrefix), r.manifestBytes()...))),
		"wrong purpose": base64.StdEncoding.EncodeToString(ed25519.Sign(r.priv, append([]byte("af-ssh-connect/v1\n"), r.manifestBytes()...))),
		"no prefix":     base64.StdEncoding.EncodeToString(ed25519.Sign(r.priv, r.manifestBytes())),
		"garbage":       "!!!",
	} {
		r.sigOverride = sig
		a.stderr.(interface{ Reset() }).Reset()
		if rc := a.runArgs("update"); rc == 0 {
			t.Errorf("%s: accepted", name)
		}
		if readFile(t, exe) != "old binary" || r.hits["binary"] != 0 {
			t.Errorf("%s: installed or downloaded", name)
		}
	}
}

// The signature covers the exact bytes: a manifest edited after signing is refused.
func TestUpdateRefusesATamperedManifest(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	good := base64.StdEncoding.EncodeToString(ed25519.Sign(r.priv, append([]byte(fixturePrefix), r.manifestBytes()...)))
	r.sigOverride = good
	r.mutateManifest = func(m *releaseManifest) { m.Files[0].URL = "https://evil.example/bin" }
	if rc := a.runArgs("update"); rc == 0 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d", rc)
	}
}

func TestUpdateRefusesAWrongChecksumOrSize(t *testing.T) {
	cases := map[string]func(*releaseServer){
		"different bytes, same size": func(r *releaseServer) { r.serveBinary = []byte("evil binar") },
		"short download":             func(r *releaseServer) { r.serveBinary = []byte("new") },
		"long download":              func(r *releaseServer) { r.serveBinary = []byte("new binary and more") },
	}
	for name, tamper := range cases {
		r := newReleaseServer(t, "1.2.0", []byte("new binary"))
		tamper(r)
		a, exe := updateApp(t, r)
		if rc := a.runArgs("update"); rc == 0 {
			t.Errorf("%s: accepted", name)
		}
		if readFile(t, exe) != "old binary" {
			t.Errorf("%s: the binary was replaced", name)
		}
		left, _ := filepath.Glob(filepath.Join(filepath.Dir(exe), ".af-ssh-helper-update-*"))
		if len(left) != 0 {
			t.Errorf("%s: the bad download was left on disk", name)
		}
	}
}

func TestUpdateRefusesBadManifestFields(t *testing.T) {
	for name, mut := range map[string]func(*releaseManifest){
		"http url":      func(m *releaseManifest) { m.Files[0].URL = "http://example.com/bin" },
		"bad sha":       func(m *releaseManifest) { m.Files[0].SHA256 = "abc" },
		"bad name":      func(m *releaseManifest) { m.Files[0].Name = "../../etc/passwd" },
		"huge size":     func(m *releaseManifest) { m.Files[0].Size = maxBinaryBytes + 1 },
		"zero size":     func(m *releaseManifest) { m.Files[0].Size = 0 },
		"not semver":    func(m *releaseManifest) { m.Version = "latest" },
		"no such build": func(m *releaseManifest) { m.Files = m.Files[1:] },
	} {
		r := newReleaseServer(t, "1.2.0", []byte("new binary"))
		r.mutateManifest = mut
		a, exe := updateApp(t, r)
		if rc := a.runArgs("update"); rc == 0 || readFile(t, exe) != "old binary" {
			t.Errorf("%s: rc=%d", name, rc)
		}
	}
}

func TestUpdateWithoutAReleaseKeyRefusesAndSaysSo(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	a.releaseKey = ""
	for _, args := range [][]string{{"update"}, {"update", "--check"}} {
		a.stderr.(interface{ Reset() }).Reset()
		if rc := a.runArgs(args...); rc == 0 || !strings.Contains(a.errText(), "without a release key") {
			t.Fatalf("%v: rc=%d stderr=%s", args, rc, a.errText())
		}
	}
	if r.hits["manifest"] != 0 || readFile(t, exe) != "old binary" {
		t.Fatal("it contacted the channel without a key to verify with")
	}
}

func TestUpdateAddressMustBeHTTPS(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	// The same channel over plain http, which would verify and install if it were fetched.
	plain := httptest.NewServer(r.srv.Config.Handler)
	t.Cleanup(plain.Close)
	a.updateURL = plain.URL + "/manifest.json"
	a.updateClient = plain.Client()
	if rc := a.runArgs("update"); rc == 0 || r.hits["manifest"] != 0 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d hits=%d", rc, r.hits["manifest"])
	}
}

func TestUpdateRefusesAPlainHTTPDownloadAddress(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.hits["plain"]++
		_, _ = w.Write(r.binary)
	}))
	t.Cleanup(plain.Close)
	r.mutateManifest = func(m *releaseManifest) { m.Files[0].URL = plain.URL + "/bin" }
	a, exe := updateApp(t, r)
	if rc := a.runArgs("update"); rc == 0 || r.hits["plain"] != 0 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d plain hits=%d", rc, r.hits["plain"])
	}
}

func TestADevelopmentBuildIsNotUpdated(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("new binary"))
	a, exe := updateApp(t, r)
	a.version = "dev"
	if rc := a.runArgs("update"); rc == 0 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d", rc)
	}
}

// Windows cannot overwrite a running exe: the old file is renamed to .old, the new one moved in,
// and a failure in the second step puts the first back. The steps are plain renames, so they run
// here on any OS.
func TestWindowsReplaceSequence(t *testing.T) {
	dir := t.TempDir()
	exe, next := filepath.Join(dir, "af-ssh-helper.exe"), filepath.Join(dir, "next")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(next, []byte("new"), 0o755)
	if err := replaceBinary("windows", exe, next); err != nil {
		t.Fatal(err)
	}
	if readFile(t, exe) != "new" || readFile(t, exe+".old") != "old" {
		t.Fatalf("exe=%q old=%q", readFile(t, exe), readFile(t, exe+".old"))
	}
	// The second rename fails (the new file is missing): the old binary must be back in place.
	os.Remove(exe + ".old")
	if err := replaceBinary("windows", exe, filepath.Join(dir, "missing")); err == nil {
		t.Fatal("expected an error")
	}
	if readFile(t, exe) != "new" {
		t.Fatalf("rollback failed: exe=%q", readFile(t, exe))
	}
	if fileExists(exe + ".old") {
		t.Error("a failed replace left an .old file")
	}
}

func TestUnixReplaceIsOneRename(t *testing.T) {
	dir := t.TempDir()
	exe, next := filepath.Join(dir, "af"), filepath.Join(dir, "next")
	os.WriteFile(exe, []byte("old"), 0o755)
	os.WriteFile(next, []byte("new"), 0o755)
	if err := replaceBinary("linux", exe, next); err != nil || readFile(t, exe) != "new" || fileExists(next) || fileExists(exe+".old") {
		t.Fatal("unexpected state after the replace", err)
	}
}

// A server that streams without end must not fill the disk or hang the update: the download is
// cut at the size the signed manifest states.
func TestUpdateDownloadIsBoundedByTheSignedSize(t *testing.T) {
	r := newReleaseServer(t, "1.2.0", []byte("0123456789"))
	var sent atomic.Int64
	r.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(r.manifestBytes())
		case "/manifest.json.sig":
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(r.priv, append([]byte(fixturePrefix), r.manifestBytes()...)))))
		default:
			chunk := make([]byte, 64<<10)
			for i := 0; i < 512; i++ { // up to 32 MiB
				n, err := w.Write(chunk)
				sent.Add(int64(n))
				if err != nil {
					return
				}
			}
		}
	})
	a, exe := updateApp(t, r)
	if rc := a.runArgs("update"); rc == 0 || readFile(t, exe) != "old binary" {
		t.Fatalf("rc=%d", rc)
	}
	if got := sent.Load(); got > 16<<20 {
		t.Fatalf("the server was allowed to send %d bytes for a 10-byte file", got)
	}
}
