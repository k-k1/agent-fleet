package gitx

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The sharing check of the Console's projects waits on this view: one git process per working copy
// is what made the full list too slow for it.
func TestListRepoIDsMatchesTheListWithoutGit(t *testing.T) {
	f := newCacheFixture(t)
	mustGit(t, f.copyDir, "worktree", "add", "-b", "wt", filepath.Join(ReposRoot(), "copy@wt"))
	// A worktree of a bare repository, and a copy of its own whose git directory only looks like one.
	mustGit(t, f.origin, "worktree", "add", "-b", "wt2", filepath.Join(ReposRoot(), "bare@wt"))
	lookalike := filepath.Join(t.TempDir(), ".git", "worktrees")
	if err := os.MkdirAll(lookalike, 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, ReposRoot(), "init", "--separate-git-dir", filepath.Join(lookalike, "own"), "own")
	if err := os.MkdirAll(filepath.Join(ReposRoot(), "plain"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ReposRoot(), "svn", ".svn"), 0o755); err != nil {
		t.Fatal(err)
	}
	mustGit(t, ReposRoot(), "init", "importing")
	old := deps
	t.Cleanup(func() { deps = old })
	deps.RepoJobActive = func(name string) bool { return name == "importing" }
	deps.LockedRepoDirs = func() map[string]bool { return nil }
	deps.IsSvnRepo = func(dir string) bool { return filepath.Base(dir) == "svn" }
	deps.SvnRepoEntry = func(name, dir string) Repo {
		return Repo{Name: name, Path: dir, WorkingCopyID: WorkingCopyID(dir)}
	}
	calls := gitShim(t)
	get := func(query string) map[string]string {
		t.Helper()
		rec := httptest.NewRecorder()
		HandleListRepos(rec, httptest.NewRequest("GET", "/repos"+query, nil))
		var rows struct{ Repos []map[string]any }
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		for _, r := range rows.Repos {
			for k := range r {
				if query != "" && k != "name" && k != "workingCopyId" && k != "worktree" {
					t.Errorf("a row of the ids view has %q, which is not read for it: %v", k, r)
				}
			}
		}
		var got struct{ Repos []repoIDWire }
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
			t.Fatalf("GET /repos%s: %d %v %s", query, rec.Code, err, rec.Body)
		}
		ids := map[string]string{}
		for _, r := range got.Repos {
			ids[r.Name] = r.WorkingCopyID
			if r.Worktree != strings.HasSuffix(r.Name, "@wt") {
				t.Errorf("GET /repos%s: %s has worktree %v", query, r.Name, r.Worktree)
			}
		}
		return ids
	}

	ids := get("?view=ids")
	if n := calls(); n != 0 {
		t.Errorf("the ids view ran git %d times", n)
	}
	full := get("")
	if calls() == 0 {
		t.Error("the full list ran no git: the counter is not in the way")
	}
	if len(ids) != 5 || len(full) != 5 {
		t.Fatalf("want copy, copy@wt, bare@wt, own and svn: ids %v, full %v", ids, full)
	}
	for name, id := range full {
		if id == "" || ids[name] != id {
			t.Errorf("%s: ids view %q, full list %q", name, ids[name], id)
		}
	}
}
