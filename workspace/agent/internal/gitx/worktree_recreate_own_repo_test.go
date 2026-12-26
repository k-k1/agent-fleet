package gitx

import (
	"os"
	"path/filepath"
	"testing"
)

// enclosedRecreateFixture is recreateFixture with ~/repos itself made a repository that holds
// the same commit under the same branch name as app, which is what a walk up from a clone that
// lost its .git finds. app no longer has the branch, as after a worktree and branch delete.
func enclosedRecreateFixture(t *testing.T) (parent, outer, sha string) {
	t.Helper()
	parent = recreateFixture(t)
	outer = filepath.Dir(parent)
	// An inherited one would name the repository in place of the one found from a folder.
	for _, key := range []string{"GIT_DIR", "GIT_COMMON_DIR", "GIT_WORK_TREE"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	sha = commitOn(t, parent, "wip")
	gitAt(t, outer, "init", "-q", "-b", "main")
	gitAt(t, outer, "fetch", "-q", parent, "wip:refs/heads/wip")
	gitAt(t, parent, "branch", "-q", "-D", "wip")
	return parent, outer, sha
}

// repoState is what a recreate could write to a repository: its refs and its worktrees.
func repoState(t *testing.T, dir string) string {
	t.Helper()
	return gitAt(t, dir, "for-each-ref") + gitAt(t, dir, "worktree", "list", "--porcelain")
}

func loseGitDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		t.Fatal(err)
	}
}

func TestResolveRecreateStaysOnTheParentsRepository(t *testing.T) {
	parent, _, sha := enclosedRecreateFixture(t)
	tomb := &WorktreeTombstone{Name: "app@wip", Parent: parent, Head: sha, Branch: "wip"}
	gitAt(t, parent, "branch", "-q", "wip", sha)
	// The control: with its repository there, the parent offers the recorded state.
	if got := ResolveRecreate(parent, "app@wip", nil, nil, tomb); len(got) == 0 || got[0].Source != RecreateDeleted {
		t.Fatalf("candidates = %+v, want the deleted state first", got)
	}
	loseGitDir(t, parent)
	if got := ResolveRecreate(parent, "app@wip", nil, nil, tomb); len(got) != 1 || got[0].Source != RecreateNew || got[0].Ref != "" {
		t.Fatalf("candidates = %+v, want none read from the enclosing repository", got)
	}
}

// The parent's repository can go at any point of the add. Nothing may then be written to the
// repository around it, by the add or by the cleanup of a failed one.
func TestRecreateWorktreeAtStaysOnTheParentsRepository(t *testing.T) {
	cases := []struct {
		name string
		// lose arranges for parent's repository to go, and returns the candidate to recreate.
		lose func(t *testing.T, parent, sha string) RecreateCandidate
	}{
		{"before the add", func(t *testing.T, parent, sha string) RecreateCandidate {
			loseGitDir(t, parent)
			return RecreateCandidate{Source: RecreateLocal, Branch: "wip", SHA: sha}
		}},
		// The branch this attempt made is dropped again; the one outside is at the same commit.
		{"between the branch and the copy", func(t *testing.T, parent, sha string) RecreateCandidate {
			beforeCopyAdd = func() { loseGitDir(t, parent) }
			t.Cleanup(func() { beforeCopyAdd = func() {} })
			return RecreateCandidate{Source: RecreateDeleted, Branch: "wip", SHA: sha}
		}},
		// The snapshot then cannot be laid over the copy, and the cleanup removes the copy and
		// the branch.
		{"after the copy", func(t *testing.T, parent, sha string) RecreateCandidate {
			hook := "#!/bin/sh\nmv '" + filepath.Join(parent, ".git") + "' '" + filepath.Join(parent, ".git.gone") + "'\n"
			if err := os.WriteFile(filepath.Join(parent, ".git", "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
				t.Fatal(err)
			}
			return RecreateCandidate{Source: RecreateDeleted, Branch: "wip", SHA: sha, Snapshot: sha}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parent, outer, sha := enclosedRecreateFixture(t)
			cand := c.lose(t, parent, sha)
			before := repoState(t, outer)
			dir := filepath.Join(outer, "app@wip")
			if err := RecreateWorktreeAt(parent, dir, cand, ""); err == nil {
				t.Fatal("recreated without the parent's repository")
			}
			if after := repoState(t, outer); after != before {
				t.Fatalf("the enclosing repository changed:\n%s\nwas:\n%s", after, before)
			}
			if _, err := os.Stat(filepath.Join(parent, ".git")); !os.IsNotExist(err) {
				t.Fatalf("the parent kept its repository, so nothing was tested: %v", err)
			}
		})
	}
}

// A nested folder's parent is found through the worktree between them. That one losing its .git
// must not make ~/repos the parent.
func TestWorktreeHomeStaysOnTheWorktreesRepository(t *testing.T) {
	parent, outer, _ := enclosedRecreateFixture(t)
	mid := filepath.Join(outer, "app@mid")
	gitAt(t, parent, "worktree", "add", "-q", "-b", "mid", mid, "main")
	if got := worktreeHome(mid); got != realPath(parent) {
		t.Fatalf("worktreeHome = %q, want %q", got, parent)
	}
	loseGitDir(t, mid)
	if got := worktreeHome(mid); got != "" {
		t.Fatalf("worktreeHome = %q, want none without the worktree's .git", got)
	}
}

// A pin ends with its holders: the folder is then run as any other.
func TestPinOwnRepoReleases(t *testing.T) {
	parent, _, _ := enclosedRecreateFixture(t)
	loseGitDir(t, parent)
	found := func() bool { return OK(parent, "rev-parse", "--git-dir") }
	first, second := PinOwnRepo(parent), PinOwnRepo(parent)
	if found() {
		t.Fatal("a pinned folder reached the enclosing repository")
	}
	first()
	first()
	if found() {
		t.Fatal("one holder's release, twice, ended the other's pin")
	}
	second()
	if !found() {
		t.Fatal("still pinned after the last release")
	}
}
