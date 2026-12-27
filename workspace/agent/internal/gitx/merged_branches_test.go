package gitx

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// TestMergedLocalBranches runs against a real clone: the listing is all git argument and
// format syntax, so a stubbed git would prove nothing about it.
func TestMergedLocalBranches(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	root := t.TempDir()
	origin, dir := filepath.Join(root, "origin.git"), filepath.Join(root, "copy")
	mustGit(t, root, "init", "--bare", "-b", "trunk", origin)
	mustGit(t, root, "clone", origin, dir)
	mustGit(t, dir, "commit", "--allow-empty", "-m", "first")
	mustGit(t, dir, "push", "origin", "HEAD:trunk")
	mustGit(t, dir, "remote", "set-head", "origin", "trunk")

	// Offered. "zz-last" sorts after every other branch, so its row ends the output.
	mustGit(t, dir, "branch", "probe")
	mustGit(t, dir, "branch", "zz-last")
	mustGit(t, dir, "branch", "tagged")
	mustGit(t, dir, "tag", "tagged")
	mustGit(t, dir, "branch", "--track", "behind-upstream", "origin/trunk")
	mustGit(t, dir, "branch", "--track", "gone-upstream", "origin/trunk")
	mustGit(t, dir, "config", "branch.gone-upstream.merge", "refs/heads/deleted")
	// Not offered: long-lived names. trunk is what origin/HEAD names.
	mustGit(t, dir, "branch", "develop")
	mustGit(t, dir, "branch", "master")
	mustGit(t, dir, "branch", "main")
	// Not offered: merged into HEAD but ahead of its upstream.
	mustGit(t, dir, "branch", "--track", "ahead-of-upstream", "origin/trunk")
	// Not offered: diverged, its upstream and itself each hold a commit the other lacks.
	mustGit(t, dir, "switch", "-c", "side")
	mustGit(t, dir, "commit", "--allow-empty", "-m", "on the side")
	mustGit(t, dir, "push", "origin", "side")
	mustGit(t, dir, "switch", "trunk")
	mustGit(t, dir, "branch", "-D", "side")
	mustGit(t, dir, "branch", "--track", "diverged", "origin/side")
	// Not offered: checked out in a linked worktree.
	mustGit(t, dir, "worktree", "add", "-b", "in-worktree", filepath.Join(root, "wt"))

	mustGit(t, dir, "switch", "-c", "current")
	mustGit(t, dir, "commit", "--allow-empty", "-m", "second")
	mustGit(t, dir, "branch", "-f", "ahead-of-upstream", "HEAD")
	mustGit(t, dir, "branch", "-f", "diverged", "HEAD")
	// Not offered: holds a commit HEAD does not.
	mustGit(t, dir, "switch", "-c", "unmerged")
	mustGit(t, dir, "commit", "--allow-empty", "-m", "third")
	mustGit(t, dir, "switch", "current")

	want := []string{"behind-upstream", "gone-upstream", "probe", "tagged", "zz-last"}
	if got := MergedLocalBranches(dir); !slices.Equal(got, want) {
		t.Fatalf("MergedLocalBranches = %q, want %q", got, want)
	}

	// A detached HEAD must not add a pseudo row or free the branches held elsewhere.
	mustGit(t, dir, "switch", "--detach")
	wantDetached := []string{"behind-upstream", "current", "gone-upstream", "probe", "tagged", "zz-last"}
	if got := MergedLocalBranches(dir); !slices.Equal(got, wantDetached) {
		t.Fatalf("detached: MergedLocalBranches = %q, want %q", got, wantDetached)
	}
	mustGit(t, dir, "switch", "current")

	// The delete_branch handler runs `git branch -d`, so every offered name must pass it,
	// and each branch left out for its upstream must be one it refuses.
	for _, name := range want {
		mustGit(t, dir, "branch", "-d", name)
	}
	for _, name := range []string{"ahead-of-upstream", "diverged"} {
		cmd := exec.Command("git", "-C", dir, "branch", "-d", name)
		cmd.Env = os.Environ()
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Fatalf("git branch -d accepted %s, so leaving it out is wrong: %s", name, out)
		}
	}

	// Without origin/HEAD no name is known as the default, so only the fixed ones stay out.
	mustGit(t, dir, "remote", "set-head", "origin", "--delete")
	if got := MergedLocalBranches(dir); !slices.Equal(got, []string{"trunk"}) {
		t.Fatalf("no origin/HEAD: MergedLocalBranches = %q, want [trunk]", got)
	}
}
