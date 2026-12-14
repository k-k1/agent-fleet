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
