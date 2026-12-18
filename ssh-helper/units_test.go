package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSemverPrecedence(t *testing.T) {
	order := []string{"0.9.9", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0", "10.0.0"}
	for i, a := range order {
		for j, b := range order {
			va, ok1 := parseSemver(a)
			vb, ok2 := parseSemver(b)
			if !ok1 || !ok2 {
				t.Fatalf("%s or %s does not parse", a, b)
			}
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := va.compare(vb); got != want {
				t.Errorf("compare(%s, %s) = %d, want %d", a, b, got, want)
			}
		}
	}
	for _, bad := range []string{"", "dev", "1", "1.2", "1.2.3.4", "v1.2.3", "01.2.3", "1.2.x", "1.2.3-", "1.2.3-a..b", "-1.2.3", "1.2.3-01"} {
		if _, ok := parseSemver(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	if v1, _ := parseSemver("1.2.3+build5"); v1.compare(semver{major: 1, minor: 2, patch: 3}) != 0 {
		t.Error("build metadata took part in precedence")
	}
	if !newerThan("1.0.1", "1.0.0") || newerThan("1.0.0", "1.0.0") || newerThan("0.9.0", "1.0.0") || newerThan("1.0.0", "dev") || newerThan("x", "1.0.0") {
		t.Error("newerThan")
	}
}

func TestNormalizeOrigin(t *testing.T) {
	good := map[string]string{
		"https://af.example.com":      "https://af.example.com",
		"https://AF.Example.COM/":     "https://af.example.com",
		"https://af.example.com:443":  "https://af.example.com",
		"https://äf.example.com":      "https://xn--f-zfa.example.com",
		"https://af.example.com:8443": "https://af.example.com:8443",
		"http://127.0.0.1:8080":       "http://127.0.0.1:8080",
		"http://[::1]:9":              "http://[::1]:9",
		"https://[2001:DB8::1]":       "https://[2001:db8::1]",
		"  https://af.example.com  ":  "https://af.example.com",
	}
	for in, want := range good {
		if got, err := normalizeOrigin(in); err != nil || got != want {
			t.Errorf("%q -> %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "af.example.com", "http://af.example.com", "http://10.1.2.3", "http://localhost.evil.com", "http://localhost", "http://localhost:8080", "http://LOCALHOST", "http://127.0.0.1.evil.com",
		"https://u:p@af.example.com", "https://af.example.com/x", "https://af.example.com?x", "https://af.example.com#x",
		"https://af.example.com:0", "https://af.example.com:99999", "ws://127.0.0.1", "file:///etc/passwd",
	} {
		if got, err := normalizeOrigin(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
	if err := checkOrigin("https://AF.example.com"); err == nil {
		t.Error("a non-canonical origin passed checkOrigin")
	}
}

func TestStreamURLAndAlias(t *testing.T) {
	if streamURL("https://af.example.com") != "wss://af.example.com/ssh/stream" || streamURL("http://127.0.0.1:80") != "ws://127.0.0.1:80/ssh/stream" {
		t.Error("streamURL")
	}
	// Origins that differ only in scheme, port or a trailing digit never share an alias (a pin).
	seen := map[string]string{}
	for _, o := range []string{"https://af.example.com", "https://af.example.com:8443", "https://af.example.com-8443", "http://127.0.0.1:8443", "https://127.0.0.1:8443", "https://[::1]", "http://[::1]", "https://a-b.example.com", "https://a.b-example.com"} {
		al := hostAlias(o)
		if prev, dup := seen[al]; dup {
			t.Errorf("%s and %s share the alias %s", prev, o, al)
		}
		seen[al] = o
		if strings.Trim(al, "abcdefghijklmnopqrstuvwxyz0123456789.-") != "" {
			t.Errorf("alias %q has characters that are not safe in known_hosts and ssh_config", al)
		}
	}
}

// The access-list decision is shared by every OS, so it is checked here even though only Windows
// gathers the entries.
func TestACLTooWide(t *testing.T) {
	const me = "S-1-5-21-1-2-3-1001"
	const (
		everyone = "S-1-1-0"
		users    = "S-1-5-32-545"
		admins   = "S-1-5-32-544"
	)
	for name, tc := range map[string]struct {
		entries []aclEntry
		hasDACL bool
		wide    bool
	}{
		"only me":                             {[]aclEntry{{me, true, 0x1f01ff}}, true, false},
		"me and system":                       {[]aclEntry{{me, true, 1}, {sidLocalSystem, true, 1}}, true, false},
		"everyone":                            {[]aclEntry{{me, true, 1}, {everyone, true, 1}}, true, true},
		"users group (the inherited default)": {[]aclEntry{{me, true, 1}, {users, true, 0x1200a9}}, true, true},
		"administrators (allowed by SID)":     {[]aclEntry{{me, true, 1}, {admins, true, 1}}, true, false},
		"no list means everyone":              {nil, false, true},
		"a deny for others is fine":           {[]aclEntry{{everyone, false, 0x1f01ff}, {me, true, 1}}, true, false},
		"an allow with no rights":             {[]aclEntry{{everyone, true, 0}, {me, true, 1}}, true, false},
		"unknown trustee fails closed":        {[]aclEntry{{"unknown", true, 1}}, true, true},
	} {
		err := aclTooWide(tc.entries, tc.hasDACL, me)
		if (err != nil) != tc.wide {
			t.Errorf("%s: err = %v, want wide=%v", name, err, tc.wide)
		}
	}
}

func TestKeyFilesAreCreatedPrivateAndCheckedBeforeUse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("see TestACLTooWide")
	}
	s := &store{root: filepath.Join(t.TempDir(), "cfg")}
	if err := s.ensureDirs("https://af.example.com"); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.originDir("https://af.example.com"), "secret")
	if err := writeSecret(p, []byte("s")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{p, filepath.Dir(p), s.root} {
		fi, _ := os.Stat(path)
		want := os.FileMode(0o600)
		if fi.IsDir() {
			want = 0o700
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	if b, err := readPrivate(p); err != nil || string(b) != "s" {
		t.Fatal(b, err)
	}
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660, 0o644, 0o777} {
		os.Chmod(p, mode)
		if _, err := readPrivate(p); err == nil || !strings.Contains(err.Error(), "other users") {
			t.Errorf("mode %v: %v", mode, err)
		}
	}
	os.Chmod(p, 0o600)
	link := filepath.Join(filepath.Dir(p), "link")
	_ = os.Symlink(p, link)
	if _, err := readPrivate(link); err == nil {
		t.Error("a symlink was read as the key file")
	}
}

// A link or a wide folder anywhere in the helper's path is refused, so the key, the pin and the
// record are never read from or written to somewhere else, and nothing is deleted through a link.
func TestTheHelpersFoldersAreNotLinksAndNotOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("reparse points are refused by code only compiled here")
	}
	base := t.TempDir()
	elsewhere := filepath.Join(base, "elsewhere")
	os.Mkdir(elsewhere, 0o700)
	os.WriteFile(filepath.Join(elsewhere, "keep"), []byte("x"), 0o600)
	s := &store{root: filepath.Join(base, "cfg")}
	if err := os.Symlink(elsewhere, s.root); err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDirs("https://af.example.com"); err == nil {
		t.Fatal("a linked root was accepted")
	}
	if err := s.pin("a", testHostKey(t), nil); err == nil {
		t.Fatal("a pin was written through a link")
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "known_hosts")); err == nil {
		t.Fatal("the pin landed in the linked folder")
	}
	os.Remove(s.root)
	os.Mkdir(s.root, 0o755)
	if err := s.ensureDirs(""); err == nil || !strings.Contains(err.Error(), "other users") {
		t.Fatalf("a world-readable folder: %v", err)
	}
	// Removing an origin never reaches outside it or removes files that are not the helper's.
	os.Chmod(s.root, 0o700)
	o := "https://af.example.com"
	if err := s.ensureDirs(o); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(s.originDir(o), "mine-not"), []byte("user file"), 0o600)
	os.WriteFile(filepath.Join(s.originDir(o), "key"), []byte("k"), 0o600)
	if err := s.removeDevice(o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.originDir(o), "mine-not")); err != nil {
		t.Fatal("a file the helper did not create was deleted")
	}
	if _, err := os.Stat(filepath.Join(s.originDir(o), "key")); err == nil {
		t.Fatal("the key was kept")
	}
}

func TestParseHostKey(t *testing.T) {
	good := testHostKey(t)
	if c, fp, err := parseHostKey(good); err != nil || c != good || !strings.HasPrefix(fp, "SHA256:") {
		t.Fatal(c, fp, err)
	}
	short := strings.Fields(good)[1]
	for _, bad := range []string{"", "ssh-ed25519", "ssh-ed25519 " + short[:len(short)-8] + "AAAA", "ssh-rsa " + rsaLikeBlob(), good + " comment", good + "\nssh-ed25519 AAAA", "ssh-ed25519 AAAA", "SSH-ED25519 " + strings.Fields(good)[1], "bad;type " + strings.Fields(good)[1]} {
		if _, _, err := parseHostKey(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseFlags(t *testing.T) {
	var w, y bool
	var n string
	pos, err := parseFlags([]string{"--write", "https://x", "--name=foo", "-yes"}, map[string]*bool{"write": &w, "yes": &y}, map[string]*string{"name": &n})
	if err != nil || !w || !y || n != "foo" || len(pos) != 1 {
		t.Fatal(pos, err, w, y, n)
	}
	if _, err := parseFlags([]string{"--nope"}, nil, nil); err == nil {
		t.Error("unknown flag accepted")
	}
	if _, err := parseFlags([]string{"--name"}, nil, map[string]*string{"name": &n}); err == nil {
		t.Error("missing value accepted")
	}
}

func TestOriginPickedOnlyWhenUnambiguous(t *testing.T) {
	f1, f2 := newFake(t, false), newFake(t, false)
	a, _, _ := testApp(t, f1)
	if _, err := a.pickOrigin(""); err == nil {
		t.Error("no devices: expected an error")
	}
	loginOK(t, a, f1)
	if o, err := a.pickOrigin(""); err != nil || o != f1.origin {
		t.Fatal(o, err)
	}
	a.openBrowser = func(page string) error { return browserApproves(t, f2, page, nil) }
	loginOK(t, a, f2)
	if _, err := a.pickOrigin(""); err == nil {
		t.Error("two devices: expected an error naming them")
	}
}

func rsaLikeBlob() string {
	b := binaryBlob("ssh-rsa", make([]byte, 32))
	return base64.StdEncoding.EncodeToString(b)
}

func binaryBlob(kind string, key []byte) []byte { return sshKeyBlob(kind, key) }

// A pin that cannot be read exactly is not a pin: broken or repeated lines make connect refuse.
func TestBrokenOrRepeatedPinsAreErrors(t *testing.T) {
	k := testHostKey(t)
	for name, content := range map[string]string{
		"two lines":      "a " + k + "\na " + k + "\n",
		"truncated":      "a ssh-ed25519 AAAA\n",
		"two fields":     "a ssh-ed25519\n",
		"wrong key type": "a ssh-rsa " + strings.Fields(k)[1] + "\n",
	} {
		s := &store{root: t.TempDir()}
		os.Chmod(s.root, 0o700)
		if err := writeSecret(s.knownHostsPath(), []byte(content)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.pinned("a"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNormalizeOriginRefusesShellMetacharactersAndAcceptsIDN(t *testing.T) {
	for _, bad := range []string{"https://a;touch.example.com", "https://a$(id).example.com", "https://a`id`.example.com", "https://a&b.example.com", "https://a'b.example.com", "https://a|b.example.com", "https://a*b.example.com", "https://a_b.example.com", "https://-a.example.com"} {
		if got, err := normalizeOrigin(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
	if got, err := normalizeOrigin("https://bücher.example"); err != nil || got != "https://xn--bcher-kva.example" {
		t.Errorf("IDN: %q, %v", got, err)
	}
}
