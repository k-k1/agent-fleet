package gitx

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCheckUntrackedNestedReposUsesHeadIndex(t *testing.T) {
	parent := recreateFixture(t)
	dir, _ := dirtyWorktree(t, parent, "app@wip", "wip")
	gitAt(t, dir, "clone", "-q", parent, "tracked")
	gitAt(t, dir, "clone", "-q", parent, "ignored")
	writeFile(t, filepath.Join(dir, ".gitignore"), "ignored/\n")
	gitAt(t, dir, "-c", "advice.addEmbeddedRepo=false", "add", ".gitignore", "tracked")
	gitAt(t, dir, "commit", "-qm", "track a gitlink")
	head, err := worktreeHead(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkUntrackedNestedRepos(dir, head); err != nil {
		t.Fatalf("tracked or ignored repository refused: %v", err)
	}

	staged := "new/nested with\na newline"
	gitAt(t, dir, "clone", "-q", parent, staged)
	gitAt(t, dir, "-c", "advice.addEmbeddedRepo=false", "add", staged)
	var nested *NestedReposError
	if err := checkUntrackedNestedRepos(dir, head); !errors.As(err, &nested) || len(nested.Paths) != 1 || nested.Paths[0] != staged {
		t.Fatalf("staged untracked repository = %v", err)
	}

	if err := os.Remove(filepath.Join(dir, "f")); err != nil {
		t.Fatal(err)
	}
	gitAt(t, dir, "clone", "-q", parent, "f")
	if err := checkUntrackedNestedRepos(dir, head); !errors.As(err, &nested) || !slices.Contains(nested.Paths, "f") {
		t.Fatalf("preflight missed repository replacing a tracked file: %v", err)
	}
	if _, _, err := PrepareTombstone(dir, parent); !errors.As(err, &nested) || !slices.Contains(nested.Paths, "f") {
		t.Fatalf("snapshot missed repository replacing a tracked file: %v", err)
	}
}

// dirtyWorktree adds a worktree of parent on branch with one commit of its own, then leaves
// it modified, with a file deleted, an untracked file and an ignored one.
func dirtyWorktree(t *testing.T, parent, name, branch string) (dir, head string) {
	t.Helper()
	dir = filepath.Join(filepath.Dir(parent), name)
	gitAt(t, parent, "worktree", "add", "-q", "-b", branch, dir, "main")
	writeFile(t, filepath.Join(dir, ".gitignore"), "ignored.txt\n")
	writeFile(t, filepath.Join(dir, "gone.txt"), "tracked, to be deleted")
	gitAt(t, dir, "add", "-A")
	gitAt(t, dir, "commit", "-q", "-m", "wip")
	head = strings.TrimSpace(gitAt(t, dir, "rev-parse", "HEAD"))
	writeFile(t, filepath.Join(dir, "f"), "edited")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "new", "untracked.txt"), "untracked")
	writeFile(t, filepath.Join(dir, "ignored.txt"), "ignored")
	gitAt(t, dir, "add", "f") // one change staged, the rest not
	return dir, head
}

func TestPrepareTombstoneSnapshotsTheWorkingTree(t *testing.T) {
	parent := recreateFixture(t)
	dir, head := dirtyWorktree(t, parent, "app@wip", "wip")
	statusBefore := gitAt(t, dir, "status", "--porcelain")

	tomb, ok, err := PrepareTombstone(dir, parent)
	if err != nil || !ok {
		t.Fatalf("PrepareTombstone = %v, %v", ok, err)
	}
	if tomb.Head != head || tomb.Branch != "wip" || tomb.Name != "app@wip" || tomb.Parent != parent || tomb.Snapshot == "" {
		t.Fatalf("tombstone = %+v", tomb)
	}
	if p := strings.TrimSpace(gitAt(t, dir, "rev-parse", tomb.Snapshot+"^")); p != head {
		t.Errorf("snapshot parent = %s, want HEAD %s", p, head)
	}
	files := strings.Fields(gitAt(t, dir, "ls-tree", "-r", "--name-only", tomb.Snapshot))
	want := []string{".gitignore", "f", "new/untracked.txt"}
	if strings.Join(files, " ") != strings.Join(want, " ") {
		t.Errorf("snapshot files = %v, want %v (deleted and ignored ones left out)", files, want)
	}
	if got := gitAt(t, dir, "show", tomb.Snapshot+":f"); got != "edited" {
		t.Errorf("snapshot f = %q", got)
	}
	// Built in a temporary index: the worktree's own staging is exactly as it was.
	if after := gitAt(t, dir, "status", "--porcelain"); after != statusBefore {
		t.Errorf("status changed by the snapshot:\n%s\nwas\n%s", after, statusBefore)
	}
	if stash := gitAt(t, parent, "stash", "list"); stash != "" {
		t.Errorf("the shared stash was used: %s", stash)
	}
}

func TestPrepareTombstoneCleanDetachedAndUnborn(t *testing.T) {
	parent := recreateFixture(t)
	root := filepath.Dir(parent)

	clean := filepath.Join(root, "app@clean")
	gitAt(t, parent, "worktree", "add", "-q", "-b", "clean", clean, "main")
	if tomb, ok, err := PrepareTombstone(clean, parent); err != nil || !ok || tomb.Snapshot != "" || tomb.Branch != "clean" {
		t.Errorf("clean = %+v, %v, %v; want no snapshot", tomb, ok, err)
	}

	detached := filepath.Join(root, "app@det")
	gitAt(t, parent, "worktree", "add", "-q", "--detach", detached, "main")
	if tomb, ok, err := PrepareTombstone(detached, parent); err != nil || !ok || tomb.Branch != "" {
		t.Errorf("detached = %+v, %v, %v; want no branch", tomb, ok, err)
	}

	unborn := filepath.Join(root, "app@unborn")
	gitAt(t, parent, "worktree", "add", "-q", "--orphan", "-b", "unborn", unborn)
	if tomb, ok, err := PrepareTombstone(unborn, parent); err != nil || ok {
		t.Errorf("unborn = %+v, %v, %v; want nothing to record", tomb, ok, err)
	}
}

// A HEAD that does not resolve is unborn only when git's status says so: a worktree whose HEAD
// names a missing commit (status fails there) is an error, not a worktree with nothing to pin.
func TestPrepareTombstoneRefusesAHeadItCannotRead(t *testing.T) {
	parent := recreateFixture(t)
	dir := filepath.Join(filepath.Dir(parent), "app@bad")
	gitAt(t, parent, "worktree", "add", "-q", "-b", "bad", dir, "main")
	writeFile(t, filepath.Join(parent, ".git", "worktrees", "app@bad", "HEAD"), strings.Repeat("1", 40)+"\n")
	if tomb, ok, err := PrepareTombstone(dir, parent); err == nil || ok {
		t.Fatalf("PrepareTombstone = %+v, %v, %v; want an error", tomb, ok, err)
	}

	// A half-written branch ref: `git status` reports "(initial)" as for an unborn branch, but
	// the branch is there and holds commits.
	torn := filepath.Join(filepath.Dir(parent), "app@torn")
	gitAt(t, parent, "worktree", "add", "-q", "-b", "torn", torn, "main")
	writeFile(t, filepath.Join(parent, ".git", "refs", "heads", "torn"), "abc")
	if st, err := GitStatus(torn); err != nil || !st.Unborn {
		t.Fatalf("the fixture's status = %+v, %v; want git to report it unborn", st, err)
	}
	if tomb, ok, err := PrepareTombstone(torn, parent); err == nil || ok {
		t.Fatalf("PrepareTombstone(torn ref) = %+v, %v, %v; want an error", tomb, ok, err)
	}
}

// A branch name may end in U+00A0, which TrimSpace drops: the ref is taken as git prints it, so a
// healthy unborn branch beside one named without that character is still unborn.
func TestPrepareTombstoneKeepsTheBranchNameAsGitPrintsIt(t *testing.T) {
	parent := recreateFixture(t)
	gitAt(t, parent, "branch", "draft", "main")
	dir := filepath.Join(filepath.Dir(parent), "app@nbsp")
	gitAt(t, parent, "worktree", "add", "-q", "--orphan", "-b", "draft\u00a0", dir)
	if tomb, ok, err := PrepareTombstone(dir, parent); err != nil || ok {
		t.Fatalf("PrepareTombstone = %+v, %v, %v; want an unborn branch with nothing to record", tomb, ok, err)
	}
}

// linkedGitDirsByGit's git run is bounded: a run that does not answer is no answer once
// commonDirTimeout passes, so the deletion gate it runs in is released.
func TestLinkedGitDirsByGitIsBounded(t *testing.T) {
	parent := recreateFixture(t)
	dir := filepath.Join(filepath.Dir(parent), "app@slow")
	gitAt(t, parent, "worktree", "add", "-q", "-b", "slow", dir, "main")
	writeFile(t, filepath.Join(parent, ".git", "worktrees", "app@slow", "commondir"), "../.."+strings.Repeat("\n", 4100))
	prevT, prevC := commonDirTimeout, commonDirCmd
	t.Cleanup(func() { commonDirTimeout, commonDirCmd = prevT, prevC })
	ran := false
	commonDirTimeout = 200 * time.Millisecond
	commonDirCmd = func(ctx context.Context, _ string) *exec.Cmd {
		ran = true
		return exec.CommandContext(ctx, "sleep", "30")
	}
	start := time.Now()
	_, _, linked, answered := linkedGitDirsByGit(dir)
	if !ran {
		t.Fatal("the padded regular commondir did not reach the git run")
	}
	if linked || answered {
		t.Fatalf("linked=%v answered=%v for a run that never answered", linked, answered)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("returned after %v; the bound did not end the run", d)
	}
}

// linkedWorktreeByGitDir's git run is bounded: a run that does not answer reads as not linked and
// no answer once gitDirTimeout passes, so a caller can tell it from git answering.
func TestLinkedWorktreeByGitDirIsBounded(t *testing.T) {
	parent := recreateFixture(t)
	dir := filepath.Join(filepath.Dir(parent), "app@slow")
	gitAt(t, parent, "worktree", "add", "-q", "-b", "slow", dir, "main")
	if linked, answered := linkedWorktreeByGitDir(dir); !linked || !answered {
		t.Fatalf("linked=%v answered=%v for a plain linked worktree", linked, answered)
	}
	prevT, prevC := gitDirTimeout, gitDirCmd
	t.Cleanup(func() { gitDirTimeout, gitDirCmd = prevT, prevC })
	gitDirTimeout = 200 * time.Millisecond
	gitDirCmd = func(ctx context.Context, _ string) *exec.Cmd {
		return exec.CommandContext(ctx, "sleep", "30")
	}
	start := time.Now()
	if linked, answered := linkedWorktreeByGitDir(dir); linked || answered {
		t.Fatalf("linked=%v answered=%v for a run that never answered", linked, answered)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("returned after %v; the bound did not end the run", d)
	}
}

// The git run for a commondir the file rule cannot read is made only for a regular file: a pipe
// there is no answer at once, never a git run that would block inside the deletion gate.
func TestLinkedGitDirsByGitAnswersNoneForAPipe(t *testing.T) {
	parent := recreateFixture(t)
	dir := filepath.Join(filepath.Dir(parent), "app@pipe")
	gitAt(t, parent, "worktree", "add", "-q", "-b", "pipe", dir, "main")
	commondir := filepath.Join(parent, ".git", "worktrees", "app@pipe", "commondir")
	if err := os.Remove(commondir); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(commondir, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	start := time.Now()
	done := make(chan bool, 1)
	go func() {
		_, _, linked, answered := linkedGitDirsByGit(dir)
		done <- linked || answered
	}()
	select {
	case got := <-done:
		if got {
			t.Fatal("a pipe as commondir was given an answer")
		}
		// No git run at all: one would block on the pipe until mainCopyTimeout killed it.
		if d := time.Since(start); d >= mainCopyTimeout {
			t.Fatalf("answered after %v: git ran and blocked on the pipe", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("linkedGitDirsByGit blocked on a pipe")
	}
}

// The whole way round: delete a dirty worktree whose branch is then deleted too and whose
// objects are gc'd, and bring it back from the tombstone alone.
func TestRecreateFromTombstoneSurvivesGC(t *testing.T) {
	parent := recreateFixture(t)
	dir, head := dirtyWorktree(t, parent, "app@wip", "wip")
	tomb, _, err := PrepareTombstone(dir, parent)
	if err != nil {
		t.Fatal(err)
	}
	tomb.Ref = DeletedWorktreeRefPrefix + "app-wip-1"
	if err := PinDeletedWorktree(tomb); err != nil {
		t.Fatal(err)
	}
	gitAt(t, parent, "worktree", "remove", "--force", dir)
	gitAt(t, parent, "branch", "-q", "-D", "wip")
	gitAt(t, parent, "reflog", "expire", "--expire=now", "--all")
	gitAt(t, parent, "gc", "-q", "--prune=now")

	cands := ResolveRecreate(parent, "app@wip", []string{"wip"}, nil, &tomb)
	if len(cands) == 0 || cands[0] != (RecreateCandidate{Source: RecreateDeleted, Branch: "wip", SHA: head, Snapshot: tomb.Snapshot}) {
		t.Fatalf("candidates = %+v", cands)
	}
	if err := RecreateWorktreeAt(parent, dir, cands[0], ""); err != nil {
		t.Fatal(err)
	}
	if b := GitCurrentBranch(dir); b != "wip" || strings.TrimSpace(gitAt(t, dir, "rev-parse", "HEAD")) != head {
		t.Errorf("recreated on %s, want wip at %s", b, head)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "f")); string(got) != "edited" {
		t.Errorf("f = %q, want the uncommitted edit", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "new", "untracked.txt")); string(got) != "untracked" {
		t.Errorf("untracked file = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "gone.txt")); !os.IsNotExist(err) {
		t.Errorf("a file deleted before the delete came back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ignored.txt")); !os.IsNotExist(err) {
		t.Errorf("an ignored file came back: %v", err)
	}
	// Everything comes back unstaged: the index is HEAD's.
	if staged := gitAt(t, dir, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("staged after recreate: %s", staged)
	}

	// Unpinned, the snapshot is no longer protected.
	UnpinDeletedWorktree(tomb)
	if OK(parent, "show-ref", "--verify", "--quiet", tomb.Ref) {
		t.Error("the pin survived UnpinDeletedWorktree")
	}
}

func TestDeletedCandidateBranchState(t *testing.T) {
	parent := recreateFixture(t)
	root := filepath.Dir(parent)
	dir, head := dirtyWorktree(t, parent, "app@wip", "wip")
	tomb, _, _ := PrepareTombstone(dir, parent)
	gitAt(t, parent, "worktree", "remove", "--force", dir)

	// The branch moved on after the delete: taking it would not be what was deleted.
	gitAt(t, parent, "branch", "-q", "-f", "wip", "main")
	c := deletedCandidate(parent, &tomb)
	if len(c) != 1 || !c[0].Moved || !c[0].NeedsNewBranch() {
		t.Fatalf("moved branch = %+v", c)
	}
	if err := RecreateWorktreeAt(parent, dir, c[0], "wip-restored"); err != nil {
		t.Fatal(err)
	}
	if b := GitCurrentBranch(dir); b != "wip-restored" || strings.TrimSpace(gitAt(t, dir, "rev-parse", "HEAD")) != head {
		t.Errorf("on a new branch = %s, want wip-restored at %s", b, head)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "f")); string(got) != "edited" {
		t.Errorf("snapshot not laid over the new branch: f = %q", got)
	}

	// Checked out elsewhere: in use, by the copy that holds it.
	gitAt(t, parent, "worktree", "add", "-q", filepath.Join(root, "app@holder"), "wip")
	if c := deletedCandidate(parent, &tomb); len(c) != 1 || c[0].InUse != "app@holder" {
		t.Fatalf("in use = %+v", c)
	}
	// Another repository's tombstone is not a candidate here.
	other := tomb
	other.Parent = filepath.Join(root, "other")
	if c := deletedCandidate(parent, &other); c != nil {
		t.Errorf("foreign tombstone = %+v", c)
	}
}
