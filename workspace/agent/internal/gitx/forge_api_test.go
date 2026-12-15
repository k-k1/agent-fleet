package gitx

import (
	"errors"
	"net/http"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func TestForgeRepoOf(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["code.example.org:3000"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://code.example.org:3000/gitea", Token: "fake-pat"}
		s.Git["vcs.example.net"] = secrets.GitEntry{Kind: ForgeGitLab, BaseURL: "https://vcs.example.net", Token: "fake-pat"}
		s.Git["plus.example"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://plus.example/team+git", Token: "fake-pat"}
		// Stored before the checks that refuse it: an encoded slash in a base is matched by nothing.
		s.Git["enc.example"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://enc.example/a%2Fb", Token: "fake-pat"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	forgeKindsReset()
	t.Cleanup(forgeKindsReset)
	cases := []struct{ origin, kind, host, repo string }{
		{"https://code.example.org:3000/gitea/o/r.git", "gitea", "code.example.org:3000", "o/r"},
		{"https://user@code.example.org:3000/gitea/o/r", "gitea", "code.example.org:3000", "o/r"},
		{"https://CODE.example.org:3000/gitea/o/r.git", "gitea", "code.example.org:3000", "o/r"},
		// Outside the sub-path, on another port, or deeper than Gitea's owner/name: not the forge's.
		{"https://code.example.org:3000/o/r.git", "", "", ""},
		{"https://code.example.org:3000/giteax/o/r.git", "", "", ""},
		{"https://code.example.org/gitea/o/r.git", "", "", ""},
		{"https://code.example.org:3000/gitea/o/r/x.git", "", "", ""},
		{"https://vcs.example.net/g/s/r.git", "gitlab", "vcs.example.net", "g/s/r"},
		{"https://vcs.example.net:443/g/r.git", "gitlab", "vcs.example.net", "g/r"},
		{"git@vcs.example.net:g/r.git", "gitlab", "vcs.example.net", "g/r"},
		{"https://vcs.example.net/g/r.git?x=1", "gitlab", "vcs.example.net", "g/r"},
		{"https://vcs.example.net/r.git", "", "", ""},
		{"https://vcs.example.net/g/../r.git", "", "", ""},
		{"http://vcs.example.net/g/r.git", "", "", ""},
		{"https://github.com/o/r.git", "", "", ""},
		{"https://user:p%40ss@vcs.example.net/g/r.git", "gitlab", "vcs.example.net", "g/r"},
		{"https://vcs.example.net/g/r.git#frag", "gitlab", "vcs.example.net", "g/r"},
		{"https://vcs.example.net/g%2Fx/r.git", "", "", ""},
		{"https://vcs.example.net/g/%2E%2E/r.git", "", "", ""},
		{"https://vcs.example.net:8443/g/r.git", "", "", ""},
		// An extra slash after the base is dropped; one before it is not the base.
		{"https://code.example.org:3000/gitea//o/r.git", "gitea", "code.example.org:3000", "o/r"},
		{"https://code.example.org:3000//gitea/o/r.git", "", "", ""},
		{"https://plus.example/team+git/o/r.git", "gitea", "plus.example", "o/r"},
		{"https://enc.example/a%2Fb/o/r.git", "", "", ""},
	}
	for _, c := range cases {
		k, h, r := ForgeRepoOf(c.origin)
		if k != c.kind || h != c.host || r != c.repo {
			t.Errorf("ForgeRepoOf(%q) = (%q, %q, %q), want (%q, %q, %q)", c.origin, k, h, r, c.kind, c.host, c.repo)
		}
	}
}

func TestForgeConnFor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	if err := secrets.Update(func(s *secrets.Data) error {
		s.Git["code.example.org:3000"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: "https://code.example.org:3000/gitea", Token: "fake-pat"}
		s.Git["github.com"] = secrets.GitEntry{User: "x", Token: "gh"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c, err := ForgeConnFor("CODE.example.org:3000")
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != ForgeGitea || c.APIBase != "https://code.example.org:3000/gitea/api/v1" || c.Client == nil {
		t.Fatalf("conn = %+v", c)
	}
	req, _ := http.NewRequest("GET", c.APIBase+"/user", nil)
	c.Authorize(req)
	if req.Header.Get("Authorization") != "token fake-pat" {
		t.Fatalf("Authorization = %q", req.Header.Get("Authorization"))
	}
	for _, h := range []string{"github.com", "nowhere.example"} {
		if _, err := ForgeConnFor(h); !errors.Is(err, ErrForgeNotConnected) {
			t.Errorf("ForgeConnFor(%q) = %v, want ErrForgeNotConnected", h, err)
		}
	}
}

// Saving or removing a forge connection moves the generation that caches derived from the
// connections compare against, and reclassifies an origin under the new base URL.
func TestForgeGenerationMovesOnChange(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	set := func(base string) {
		t.Helper()
		if err := secrets.Update(func(s *secrets.Data) error {
			s.Git["code.example.org"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: base, Token: "fake-pat"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		ForgeKindsChanged()
	}
	t.Cleanup(forgeKindsReset)
	set("https://code.example.org/old")
	g := ForgeGeneration()
	if _, _, r := ForgeRepoOf("https://code.example.org/old/o/r.git"); r != "o/r" {
		t.Fatalf("under /old: %q", r)
	}
	set("https://code.example.org/new")
	if ForgeGeneration() == g {
		t.Fatal("a changed connection left the generation")
	}
	if _, _, r := ForgeRepoOf("https://code.example.org/old/o/r.git"); r != "" {
		t.Fatalf("the old base URL still classifies: %q", r)
	}
}

// Whoever can read a new connection must see the new generation: a reader that got the new one
// under the old number would pass for a reader of the connection before it. Checked with the lock
// held, where nobody else can read yet; the window itself is too short to hit by racing for it.
func TestForgeGenerationMovesBeforeTheNewConnectionCanBeRead(t *testing.T) {
	t.Cleanup(forgeKindsReset)
	forgeKinds.Lock()
	defer forgeKinds.Unlock()
	forgeKinds.loaded = true
	before := ForgeGeneration()
	forgeKindsDropLocked()
	if forgeKinds.loaded || ForgeGeneration() == before {
		t.Fatalf("loaded=%v generation %d -> %d, want the cache dropped and the generation moved under one lock",
			forgeKinds.loaded, before, ForgeGeneration())
	}
}
