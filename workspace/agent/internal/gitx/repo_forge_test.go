package gitx

import (
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// GET /repos names the connected forge a copy's origin is on, follows a replaced connection with no
// git file changed, and never repeats what an origin URL carries.
func TestRepoListNamesTheConnectedForge(t *testing.T) {
	f := newCacheFixture(t)
	t.Cleanup(forgeKindsReset)
	connect := func(base string) {
		t.Helper()
		if err := secrets.Update(func(s *secrets.Data) error {
			s.Git["code.example.org:3000"] = secrets.GitEntry{Kind: ForgeGitea, BaseURL: base, Token: "fake-pat"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		ForgeKindsChanged()
	}
	list := func() *RepoForge {
		repos := []Repo{{Name: filepath.Base(f.copyDir), Path: f.copyDir}}
		fillGitFacts(listCache, repos, []int{0}, f.global)
		return repos[0].Forge
	}
	mustGit(t, f.copyDir, "remote", "set-url", "origin", "https://me:pass@code.example.org:3000/team-a/O/r.git")
	if got := list(); got != nil {
		t.Fatalf("forge = %+v with nothing connected", got)
	}
	connect("https://code.example.org:3000/team-a")
	want := RepoForge{Kind: ForgeGitea, Base: "https://code.example.org:3000/team-a", Repo: "O/r"}
	if got := list(); got == nil || *got != want {
		t.Fatalf("forge = %+v, want %+v", got, want)
	}
	if _, id := listCache.inspect(f.copyDir, f.global); id.forgeOrigin != "https://code.example.org:3000/team-a/O/r.git" {
		t.Fatalf("cached origin = %q, want it without the credential", id.forgeOrigin)
	}
	connect("https://code.example.org:3000/team-b")
	if got := list(); got != nil {
		t.Fatalf("forge = %+v after the host's connection moved to another base", got)
	}
}
