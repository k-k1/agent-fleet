package gitx

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// oddHosts are connections whose host can be written another way: one stored as it was typed
// before hosts were spelled one way, one stored in the one spelling, and an IPv6 address.
func oddHosts() map[string]secrets.GitEntry {
	return map[string]secrets.GitEntry{
		"old.example:08443":  {Kind: ForgeGitea, BaseURL: "https://old.example:08443/tea", Token: "fake-old", Login: "bob"},
		"new.example:8443":   {Kind: ForgeGitLab, BaseURL: "https://new.example:8443/gl", Token: "fake-new", Login: "ann"},
		"[2001:db8::1]:8443": {Kind: ForgeGitLab, BaseURL: "https://[2001:db8::1]:8443", Token: "fake-v6"},
	}
}

func TestForgeOriginsAreMatchedInAnySpellingOfTheHost(t *testing.T) {
	forgeCLIWorld(t, oddHosts())
	for _, c := range []struct{ origin, kind, key, repo, host string }{
		{"https://old.example:08443/tea/o/r.git", ForgeGitea, "old.example:08443", "o/r", "old.example"},
		{"https://Old.example:8443/tea/o/r.git", ForgeGitea, "old.example:08443", "o/r", "old.example"},
		{"https://new.example:08443/gl/g/p.git", ForgeGitLab, "new.example:8443", "g/p", "new.example"},
		{"https://[2001:db8::1]:8443/g/s/p.git", ForgeGitLab, "[2001:db8::1]:8443", "g/s/p", "[2001:db8::1]"},
		{"https://me@[2001:DB8:0:0::1]:08443/g/p", ForgeGitLab, "[2001:db8::1]:8443", "g/p", "[2001:db8::1]"},
		{"https://[2001:db8::2]:8443/g/p.git", "", "", "", "[2001:db8::2]"},
		{"https://[2001:db8::1]/g/p.git", "", "", "", "[2001:db8::1]"},
		{"git@[2001:db8::2]:g/p.git", "", "", "", "[2001:db8::2]"},
		{"ssh://git@[2001:db8::2]:22/g/p.git", "", "", "", "[2001:db8::2]"},
	} {
		kind, key, repo := ForgeRepoOf(c.origin)
		if kind != c.kind || key != c.key || repo != c.repo {
			t.Errorf("ForgeRepoOf(%q) = %q %q %q, want %q %q %q", c.origin, kind, key, repo, c.kind, c.key, c.repo)
		}
		slug := c.kind
		if slug == "" {
			slug = c.host
		}
		if p, h := gitProviderHost(c.origin); p != slug || h != c.host {
			t.Errorf("gitProviderHost(%q) = %q %q, want %q %q", c.origin, p, h, slug, c.host)
		}
	}
	if got := gitRemotePath("ssh://git@[2001:db8::2]:22/g/p.git"); got != "g/p" {
		t.Errorf("gitRemotePath = %q", got)
	}
	t.Setenv("AF_INTERNAL_GIT_HOST", "[2001:0DB8:0::9]:8443")
	if p, _ := gitProviderHost("https://[2001:db8::9]/o/r.git"); p != "internal" {
		t.Errorf("the internal git at an IPv6 address is %q", p)
	}
	// A change under either spelling is the connection's.
	fp := ForgeFingerprint("old.example:8443")
	if fp == "" || fp != ForgeFingerprint("old.example:08443") {
		t.Fatalf("one connection, two identities: %q %q", fp, ForgeFingerprint("old.example:08443"))
	}
	ForgeConnChanged("old.example:8443")
	if now := ForgeFingerprint("old.example:08443"); now == fp || now != ForgeFingerprint("old.example:8443") {
		t.Errorf("identity after a save: %q, was %q", now, fp)
	}
}

// glab and tea compare the server they are given with the remote as text, so each gets the
// connection's token with the host as its repository has it.
func TestForgeCredSpellsTheHostAsTheRemoteDoes(t *testing.T) {
	forgeCLIWorld(t, oddHosts())
	got := forgeCred(t, cliRepoAt(t, "https://new.example:08443/gl/g/p.git"), "glab")
	if got["host"] != "new.example:08443" || got["base"] != "https://new.example:08443/gl" || got["token"] != "fake-new" {
		t.Fatalf("glab: %v", got)
	}
	if cfg, err := os.ReadFile(filepath.Join(got["config_dir"], "config.yml")); err != nil || !strings.Contains(string(cfg), `"new.example:08443":`) ||
		!strings.Contains(string(cfg), `api_host: "new.example:08443/gl"`) {
		t.Fatalf("glab config %q %v", cfg, err)
	}
	for _, c := range []struct{ origin, host, base string }{
		{"https://old.example:8443/tea/o/r.git", "old.example:8443", "https://old.example:8443/tea"},
		{"https://old.example:08443/tea/o/r.git", "old.example:08443", "https://old.example:08443/tea"},
	} {
		if got := forgeCred(t, cliRepoAt(t, c.origin), "tea"); got["host"] != c.host || got["base"] != c.base || got["token"] != "fake-old" {
			t.Errorf("tea in %s: %v", c.origin, got)
		}
	}
	root := cliRepoAt(t, "")
	for flag, host := range map[string]string{
		"new.example:08443/g/p":                "new.example:08443",
		"[2001:db8::1]:8443/g/p":               "[2001:db8::1]:8443",
		"https://[2001:db8:0::1]:8443/g/p.git": "[2001:db8:0::1]:8443",
	} {
		if got := forgeCred(t, root, "glab", "--repo", flag); got["host"] != host || got["token"] == "" {
			t.Errorf("glab -R %s: %v", flag, got)
		}
	}
	// Two spellings among the remotes: glab is given the connection's own.
	two := cliRepoAt(t, "https://github.com/o/r.git")
	git(t, two, "remote", "add", "a", "https://new.example:008443/gl/g/p.git")
	git(t, two, "remote", "add", "b", "https://new.example:8443/gl/g/p.git")
	git(t, two, "remote", "add", "c", "https://new.example:08443/gl/g/p.git")
	if got := forgeCred(t, two, "glab"); got["host"] != "new.example:8443" || got["base"] != "https://new.example:8443/gl" {
		t.Errorf("two spellings: %v", got)
	}
}

// The commit identity of a connection reaches the repositories whose origin spells its host
// another way, and is saved under the connection's own key.
func TestForgeIdentityReachesOriginsInAnySpelling(t *testing.T) {
	forgeCLIWorld(t, oddHosts())
	dir := filepath.Join(ReposRoot(), "r")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	git(t, dir, "remote", "add", "origin", "https://old.example:8443/tea/o/r.git")
	if h := remoteHost(dir); h != "old.example:08443" {
		t.Errorf("remoteHost = %q, want the connection's key", h)
	}
	applyGitIdentity(dir)
	if got := gitConfigLocalGet(dir, "user.name"); got != "bob" {
		t.Errorf("user.name = %q, want the connected account's", got)
	}
	r := httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{"name":"Bob B"}`))
	r.SetPathValue("host", "old.example:8443")
	w := httptest.NewRecorder()
	HandleGitProviderIdentityPut(w, r)
	s, err := secrets.Load()
	if err != nil || w.Code != http.StatusOK || len(s.GitIdentity) != 1 || s.GitIdentity["old.example:08443"].Name != "Bob B" {
		t.Errorf("identity: %d %s, stored %+v %v", w.Code, w.Body, s.GitIdentity, err)
	}
	if got := gitConfigLocalGet(dir, "user.name"); got != "Bob B" {
		t.Errorf("user.name after the change = %q", got)
	}
}
