package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// foreignRepoLayouts are the repositories with no working copy of their own under a fresh HOME:
// a bare repository outside ~/repos, and a --separate-git-dir repository whose working copy is
// ~/repos/app. Each returns its common git directory (resolved) and its working copy ("" for the
// bare one).
var foreignRepoLayouts = []struct {
	name   string
	layout func(t *testing.T, home string) (common, main string)
}{
	{"bare repository", func(t *testing.T, home string) (string, string) {
		seed := filepath.Join(home, "seed")
		gitInit(t, seed)
		bare := filepath.Join(home, "store", "app.git")
		gitAt(t, home, "clone", "-q", "--bare", seed, bare)
		return realPath(bare), ""
	}},
	{"separate git dir", func(t *testing.T, home string) (string, string) {
		main := filepath.Join(home, "repos", "app")
		gd := filepath.Join(home, "gitdirs", "app.git")
		if err := os.MkdirAll(main, 0o755); err != nil || os.MkdirAll(filepath.Dir(gd), 0o755) != nil {
			t.Fatal("mkdir")
		}
		gitAt(t, main, "init", "-q", "-b", "main", "--separate-git-dir", gd)
		gitAt(t, main, "commit", "-q", "--allow-empty", "-m", "init")
		return realPath(gd), main
	}},
}

func foreignHome(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home
}

// A surviving worktree of such a repository resolves to the common git directory, where git runs
// for it and where a delete of its sibling keys its mark.
func TestRecreateParentThroughAWorktreeOfARepositoryWithoutAWorkingCopy(t *testing.T) {
	for _, tc := range foreignRepoLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home := foreignHome(t)
			common, _ := tc.layout(t, home)
			gitAt(t, common, "worktree", "add", "-q", "-b", "temp/wt", filepath.Join(home, "repos", "app@wt"), "main")
			if got, ok := RecreateParent("app@wt@child"); !ok || got != common {
				t.Fatalf("RecreateParent via a live worktree = %q, %v; want %q", got, ok, common)
			}
		})
	}
}

// A delete of a --separate-git-dir repository's worktree marks the git directory, and a recreate
// that finds the repository at its working copy still meets that mark, as does a delete of the
// working copy or of a folder holding the git directory.
func TestDeleteMarksMeetASeparateGitDirAtItsWorkingCopy(t *testing.T) {
	home := foreignHome(t)
	main := filepath.Join(home, "repos", "app")
	gd := filepath.Join(home, "repos", "store", "app.git")
	if err := os.MkdirAll(main, 0o755); err != nil || os.MkdirAll(filepath.Dir(gd), 0o755) != nil {
		t.Fatal("mkdir")
	}
	gitAt(t, main, "init", "-q", "-b", "main", "--separate-git-dir", gd)
	wt1, wt2 := filepath.Join(home, "repos", "app@wt1"), filepath.Join(home, "repos", "app@wt2")

	end, ok, _ := BeginDelete(wt1, gd)
	if !ok {
		t.Fatal("the worktree delete was refused")
	}
	if !DeleteTouches(wt2, main) {
		t.Fatal("a recreate that found the repository at its working copy did not meet the delete")
	}
	if _, ok, _ := BeginDelete(main, ""); ok {
		t.Fatal("the working copy was marked while a worktree of its git directory was being deleted")
	}
	end()
	if DeleteTouches(wt2, main) {
		t.Fatal("the mark is still met after the delete ended")
	}

	end, ok, _ = BeginDelete(filepath.Join(home, "repos", "store"), "")
	if !ok {
		t.Fatal("the folder delete was refused")
	}
	defer end()
	if !DeleteTouches(wt2, main) {
		t.Fatal("a recreate did not meet the delete of the folder holding the git directory")
	}
}

// sameRepository compares common git directories as git spells them, and only of places git runs:
// a name ending in a space is another repository, and a folder that is no repository is not the
// repository that holds it.
func TestSameRepository(t *testing.T) {
	home := foreignHome(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	a, b := filepath.Join(home, "x.git"), filepath.Join(home, "x.git ")
	gitAt(t, home, "clone", "-q", "--bare", seed, a)
	gitAt(t, home, "clone", "-q", "--bare", seed, b)
	if sameRepository(a, b) {
		t.Fatal("two repositories whose names differ by a trailing space read as one")
	}
	main := filepath.Join(home, "repos", "app")
	gd := filepath.Join(home, "gitdirs", "app.git ")
	if err := os.MkdirAll(main, 0o755); err != nil || os.MkdirAll(filepath.Dir(gd), 0o755) != nil {
		t.Fatal("mkdir")
	}
	gitAt(t, main, "init", "-q", "-b", "main", "--separate-git-dir", gd)
	if !sameRepository(gd, main) {
		t.Fatal("a separate git directory whose name ends in a space is not its working copy's repository")
	}
	plain := filepath.Join(seed, "sub")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if sameRepository(plain, seed) || sameRepository("", seed) {
		t.Fatal("a folder that is no repository read as the repository holding it")
	}
}

// The tombstone's repository is taken only while it holds the recorded commit: a path that now
// holds another repository is not it.
func TestTombstoneRepository(t *testing.T) {
	home := foreignHome(t)
	common, _ := foreignRepoLayouts[0].layout(t, home)
	head := strings.TrimSpace(gitAt(t, common, "rev-parse", "main"))
	tomb := &WorktreeTombstone{Parent: common, Head: head}
	if got, ok := TombstoneRepository(tomb); !ok || got != common {
		t.Fatalf("TombstoneRepository = %q, %v; want %q", got, ok, common)
	}
	if err := os.RemoveAll(common); err != nil {
		t.Fatal(err)
	}
	gitAt(t, home, "init", "-q", "--bare", common)
	// Not gitInit: its commit is the seed's, byte for byte, so the history would be the same.
	other := filepath.Join(home, "other")
	gitAt(t, home, "init", "-q", "-b", "main", other)
	gitAt(t, other, "commit", "-q", "--allow-empty", "-m", "another history")
	gitAt(t, other, "push", "-q", common, "main")
	if got, ok := TombstoneRepository(tomb); ok {
		t.Fatalf("another repository at the same path was taken: %q", got)
	}
	if _, ok := TombstoneRepository(&WorktreeTombstone{Head: head}); ok {
		t.Fatal("a tombstone with no parent was taken")
	}
}

// A separate git directory's working copy holds its HEAD's branch, unlike a bare repository's HEAD:
// a recreate there must take a new branch.
func TestBranchOccupantsOfASeparateGitDir(t *testing.T) {
	home := foreignHome(t)
	common, _ := foreignRepoLayouts[1].layout(t, home)
	if occ := branchOccupants(common)["main"]; occ == "" {
		t.Fatal("the working copy's branch is not occupied")
	}
}
