package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testVersion  = "1.2.3"
	testBase     = "https://example.com/dl/ssh-helper-v1.2.3"
	testReleased = "2026-12-01T10:00:00Z"
)

func newKey(t *testing.T) (ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	p, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k, p
}

// fakeFiles writes one distinct file per platform; the content is never executed here.
func fakeFiles(t *testing.T, version string) string {
	t.Helper()
	dir := t.TempDir()
	for _, goos := range oses {
		for _, goarch := range arches {
			n := FileName(version, goos, goarch)
			if err := os.WriteFile(filepath.Join(dir, n), []byte("binary "+n+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

func mustManifest(t *testing.T, dir string) []byte {
	t.Helper()
	m, err := BuildManifest(dir, testVersion, testBase, testReleased)
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestManifestContractShape(t *testing.T) {
	b := mustManifest(t, fakeFiles(t, testVersion))
	var got struct {
		Version  string `json:"version"`
		Released string `json:"released"`
		Files    []map[string]any
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	if got.Version != testVersion || got.Released != testReleased || len(got.Files) != 6 {
		t.Fatalf("header/files wrong: %+v", got)
	}
	f := got.Files[0]
	for _, k := range []string{"os", "arch", "name", "url", "sha256", "size"} {
		if _, ok := f[k]; !ok {
			t.Errorf("file entry lacks %q: %v", k, f)
		}
	}
	for _, f := range got.Files {
		if f["os"] == "windows" && !strings.HasSuffix(f["name"].(string), ".exe") {
			t.Errorf("windows file without .exe: %v", f)
		}
	}
	// install.sh picks a platform's line out of the manifest with sed.
	if n := strings.Count(string(b), "\n{\"os\":"); n != 6 {
		t.Errorf("expected one file per line, got %d", n)
	}
}

func TestManifestIsDeterministic(t *testing.T) {
	dir := fakeFiles(t, testVersion)
	if a, b := mustManifest(t, dir), mustManifest(t, dir); !bytes.Equal(a, b) {
		t.Fatal("same inputs gave different bytes")
	}
}

func TestBuildManifestRefuses(t *testing.T) {
	dir := fakeFiles(t, testVersion)
	cases := map[string]func() error{
		"http base":  func() error { _, e := BuildManifest(dir, testVersion, "http://example.com/x", testReleased); return e },
		"bad semver": func() error { _, e := BuildManifest(dir, "1.2", testBase, testReleased); return e },
		"bad time":   func() error { _, e := BuildManifest(dir, testVersion, testBase, "yesterday"); return e },
		"missing platform": func() error {
			os.Remove(filepath.Join(dir, FileName(testVersion, "darwin", "arm64")))
			_, e := BuildManifest(dir, testVersion, testBase, testReleased)
			return e
		},
	}
	for name, f := range cases {
		if f() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestValidateRefusesBrokenDocuments(t *testing.T) {
	good, _ := ParseManifest(mustManifest(t, fakeFiles(t, testVersion)))
	mut := map[string]func(m *Manifest){
		"http url":  func(m *Manifest) { m.Files[0].URL = "http://example.com/x" },
		"bad sha":   func(m *Manifest) { m.Files[0].SHA256 = "ABC" },
		"zero size": func(m *Manifest) { m.Files[0].Size = 0 },
		"bad name":  func(m *Manifest) { m.Files[0].Name = "../evil" },
		"duplicate": func(m *Manifest) { m.Files[1] = m.Files[0] },
		"unknown":   func(m *Manifest) { m.Files[0].OS = "plan9" },
		"short":     func(m *Manifest) { m.Files = m.Files[:5] },
	}
	for name, f := range mut {
		m := *good
		m.Files = append([]File(nil), good.Files...)
		f(&m)
		if m.Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestSignVerifyRoundTrip(t *testing.T) {
	k, pub := newKey(t)
	m := mustManifest(t, fakeFiles(t, testVersion))
	sig := SignManifest(k, m)
	if err := VerifyManifest(pub, m, sig); err != nil {
		t.Fatal(err)
	}
	if SignManifest(k, m) != sig {
		t.Error("ed25519 signatures are deterministic; the same input gave a different one")
	}
}

func TestVerifyManifestRefuses(t *testing.T) {
	k, pub := newKey(t)
	_, other := newKey(t)
	m := mustManifest(t, fakeFiles(t, testVersion))
	sig := SignManifest(k, m)

	tampered := bytes.Replace(m, []byte(`"size":`), []byte(`"size":1`), 1)
	if VerifyManifest(pub, tampered, sig) == nil {
		t.Error("tampered manifest verified")
	}
	if VerifyManifest(other, m, sig) == nil {
		t.Error("wrong key verified")
	}
	if VerifyManifest(pub, m, "not base64!") == nil || VerifyManifest(pub, m, "") == nil {
		t.Error("garbage signature verified")
	}
	// A signature over the bare bytes, without the domain prefix, must not count.
	bare := base64.StdEncoding.EncodeToString(ed25519.Sign(k, m))
	if VerifyManifest(pub, m, bare) == nil {
		t.Error("signature without the domain prefix verified")
	}
}

func TestSSHSignatureRoundTripAndRefusals(t *testing.T) {
	k, pub := newKey(t)
	_, other := newKey(t)
	m := mustManifest(t, fakeFiles(t, testVersion))
	sig := SignSSH(k, m)
	if err := VerifySSH(pub, m, sig); err != nil {
		t.Fatal(err)
	}
	if VerifySSH(pub, append(m, ' '), sig) == nil {
		t.Error("tampered manifest verified")
	}
	if VerifySSH(other, m, sig) == nil {
		t.Error("wrong key verified")
	}
	if !bytes.Equal(sig, SignSSH(k, m)) {
		t.Error("not deterministic")
	}
}

// ssh-keygen is what the installers use, so it is the judge of the SSHSIG form.
func TestSSHSignatureAgainstSSHKeygen(t *testing.T) {
	sk, err := exec.LookPath("ssh-keygen")
	if err != nil {
		if os.Getenv("AF_REQUIRE_INSTALLER_TESTS") != "" {
			t.Fatal("ssh-keygen is required in CI")
		}
		t.Skip("no ssh-keygen")
	}
	k, pub := newKey(t)
	_, other := newKey(t)
	m := mustManifest(t, fakeFiles(t, testVersion))
	dir := t.TempDir()
	write := func(n string, b []byte) string {
		p := filepath.Join(dir, n)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sigFile := write("m.sshsig", SignSSH(k, m))
	verify := func(signers string, msg []byte) error {
		c := exec.Command(sk, "-Y", "verify", "-f", write("allowed", []byte(signers)), "-I", SSHPrincipal, "-n", SSHNamespace, "-s", sigFile)
		c.Stdin = bytes.NewReader(msg)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Logf("ssh-keygen: %s", out)
		}
		return err
	}
	if err := verify(AllowedSigners(pub), m); err != nil {
		t.Fatalf("ssh-keygen refused our signature: %v", err)
	}
	if verify(AllowedSigners(pub), append(m, ' ')) == nil {
		t.Error("ssh-keygen accepted a tampered manifest")
	}
	if verify(AllowedSigners(other), m) == nil {
		t.Error("ssh-keygen accepted the wrong key")
	}
}

func TestCheckFilesRefusesTamperedFile(t *testing.T) {
	dir := fakeFiles(t, testVersion)
	m, _ := ParseManifest(mustManifest(t, dir))
	if err := m.CheckFiles(dir); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, FileName(testVersion, "linux", "amd64"))
	if err := os.WriteFile(name, []byte("binary evil.....\n"), 0o755); err != nil { // same length
		t.Fatal(err)
	}
	if m.CheckFiles(dir) == nil {
		t.Error("same-size tampered file passed")
	}
	if err := os.WriteFile(name, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if m.CheckFiles(dir) == nil {
		t.Error("truncated file passed")
	}
}

func TestStamp(t *testing.T) {
	_, pub := newKey(t)
	script := "KEY='" + placeholderKey + "'\nCH='" + placeholderChannel + "'\n"
	out, err := Stamp(script, pub, "https://example.com/ch/")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, SSHPublicBlob(pub)) || !strings.Contains(out, "'https://example.com/ch'") {
		t.Errorf("not stamped: %s", out)
	}
	for _, bad := range []string{"http://example.com", "https://x.example/a b", "https://x.example/'; rm"} {
		if _, err := Stamp(script, pub, bad); err == nil {
			t.Errorf("channel %q accepted", bad)
		}
	}
	if _, err := Stamp("KEY='"+placeholderKey+"'\n", pub, "https://example.com"); err == nil {
		t.Error("an installer without the channel placeholder was accepted")
	}
	if _, err := Stamp(script+"X='@@AF_OTHER@@'\n", pub, "https://example.com"); err == nil {
		t.Error("a leftover placeholder was accepted")
	}
}

func TestCLIEndToEnd(t *testing.T) {
	dir := fakeFiles(t, testVersion)
	var kg bytes.Buffer
	if err := run([]string{"keygen"}, &kg); err != nil {
		t.Fatal(err)
	}
	f := strings.Fields(kg.String())
	seed, pub := f[1], f[3]
	t.Setenv(keyEnv, seed)

	steps := [][]string{
		{"manifest", "-dir", dir, "-version", testVersion, "-base-url", testBase, "-released", testReleased},
		{"sign", "-dir", dir, "-pub", pub},
		{"verify", "-dir", dir, "-pub", pub},
	}
	for _, s := range steps {
		if err := run(s, &bytes.Buffer{}); err != nil {
			t.Fatalf("%v: %v", s[0], err)
		}
	}
	sums, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if !strings.Contains(string(sums), "  manifest.json\n") || !strings.Contains(string(sums), "  "+FileName(testVersion, "windows", "arm64")+"\n") {
		t.Errorf("SHA256SUMS incomplete:\n%s", sums)
	}

	// A file changed after signing, and a manifest changed after signing, are both refused.
	name := filepath.Join(dir, FileName(testVersion, "darwin", "amd64"))
	orig, _ := os.ReadFile(name)
	os.WriteFile(name, []byte("tampered"), 0o755)
	if run([]string{"verify", "-dir", dir, "-pub", pub}, &bytes.Buffer{}) == nil {
		t.Error("tampered file verified")
	}
	os.WriteFile(name, orig, 0o755)
	mp := filepath.Join(dir, "manifest.json")
	mb, _ := os.ReadFile(mp)
	os.WriteFile(mp, bytes.Replace(mb, []byte(testReleased), []byte("2026-12-02T10:00:00Z"), 1), 0o644)
	if run([]string{"verify", "-dir", dir, "-pub", pub}, &bytes.Buffer{}) == nil {
		t.Error("tampered manifest verified")
	}
	os.WriteFile(mp, mb, 0o644)

	// Another key's public half: the seed in the environment does not belong to it.
	_, other := newKey(t)
	if run([]string{"sign", "-dir", dir, "-pub", base64.StdEncoding.EncodeToString(other)}, &bytes.Buffer{}) == nil {
		t.Error("signed with a key that is not the published one")
	}
	if run([]string{"verify", "-dir", dir, "-pub", base64.StdEncoding.EncodeToString(other)}, &bytes.Buffer{}) == nil {
		t.Error("verified against another key")
	}
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestCompareVersions(t *testing.T) {
	order := []string{"0.9.0", "1.0.0-rc.1", "1.0.0-rc.2", "1.0.0-rc.10", "1.0.0", "1.0.1", "1.2.3", "1.10.0", "2.0.0"}
	for i := range order {
		for j := range order {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := compareVersions(order[i], order[j]); got != want {
				t.Errorf("compare(%s, %s) = %d, want %d", order[i], order[j], got, want)
			}
		}
	}
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func publishedDir(t *testing.T, key ed25519.PrivateKey, version string) string {
	t.Helper()
	dir := fakeFiles(t, version)
	m, err := BuildManifest(dir, version, testBase, testReleased)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := m.Marshal()
	os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)
	os.WriteFile(filepath.Join(dir, "manifest.json.sig"), []byte(SignManifest(key, b)+"\n"), 0o644)
	return dir
}

func TestChannelOnlyMovesForward(t *testing.T) {
	k, pub := newKey(t)
	other, _ := newKey(t)
	cur := publishedDir(t, k, "1.2.0")
	if err := CheckChannelUpdate(pub, publishedDir(t, k, "1.3.0"), cur); err != nil {
		t.Errorf("newer stable refused: %v", err)
	}
	if err := CheckChannelUpdate(pub, publishedDir(t, k, "1.1.0"), cur); err == nil {
		t.Error("an older tag published later moved the channel back")
	}
	// The same release again is a resumed run: allowed, and uploading it changes nothing.
	if err := CheckChannelUpdate(pub, publishedDir(t, k, "1.2.0"), cur); err != nil {
		t.Errorf("re-running the same release: %v", err)
	}
	// A different build of the same version must not replace the published one.
	again := publishedDir(t, k, "1.2.0")
	mb, _ := os.ReadFile(filepath.Join(again, "manifest.json"))
	mb = bytes.Replace(mb, []byte(testReleased), []byte("2026-12-02T10:00:00Z"), 1)
	os.WriteFile(filepath.Join(again, "manifest.json"), mb, 0o644)
	os.WriteFile(filepath.Join(again, "manifest.json.sig"), []byte(SignManifest(k, mb)+"\n"), 0o644)
	if err := CheckChannelUpdate(pub, again, cur); !errors.Is(err, errNotNewer) {
		t.Errorf("a second build of 1.2.0 replaced the first: %v", err)
	}
	if err := CheckChannelUpdate(pub, publishedDir(t, k, "1.4.0-rc.1"), cur); err == nil {
		t.Error("a release candidate reached the channel")
	}
	if err := CheckChannelUpdate(pub, publishedDir(t, k, "1.3.0"), publishedDir(t, other, "1.2.0")); err == nil {
		t.Error("a channel signed by another key was overwritten silently")
	}
	if err := CheckChannelUpdate(pub, publishedDir(t, k, "1.1.0"), cur); !errors.Is(err, errNotNewer) {
		t.Errorf("a rollback must be the skippable kind of refusal, got %v", err)
	}
	// Half-finished publish of 1.3.0: only the signature, or only the manifest, was replaced.
	next := publishedDir(t, k, "1.3.0")
	half := publishedDir(t, k, "1.2.0")
	copyFile(t, filepath.Join(next, "manifest.json.sig"), filepath.Join(half, "manifest.json.sig"))
	if err := CheckChannelUpdate(pub, next, half); err != nil {
		t.Errorf("resuming after the signature was replaced: %v", err)
	}
	half = publishedDir(t, k, "1.2.0")
	copyFile(t, filepath.Join(next, "manifest.json"), filepath.Join(half, "manifest.json"))
	if err := CheckChannelUpdate(pub, next, half); err != nil {
		t.Errorf("resuming after the manifest was replaced: %v", err)
	}
	if err := CheckChannelUpdate(pub, publishedDir(t, k, "1.0.0"), ""); err != nil {
		t.Errorf("first release refused: %v", err)
	}
}

func TestCheckEmbedded(t *testing.T) {
	dir := fakeFiles(t, testVersion)
	m, _ := BuildManifest(dir, testVersion, testBase, testReleased)
	if CheckEmbedded(dir, m, "KEYB64==", "https://example.com/m.json") == nil {
		t.Error("builds without the embedded values passed")
	}
	for _, f := range m.Files {
		os.WriteFile(filepath.Join(dir, f.Name), []byte("x KEYB64== https://example.com/m.json "+testVersion), 0o755)
	}
	if err := CheckEmbedded(dir, m, "KEYB64==", "https://example.com/m.json"); err != nil {
		t.Error(err)
	}
}
