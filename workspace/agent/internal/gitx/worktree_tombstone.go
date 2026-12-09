package gitx

// What a worktree delete leaves behind, so the folder can be put back as it was (issue #1042).
//
// Removing a linked worktree keeps its branch but loses three things: which commit it was on
// (the branch may move or be deleted later, and unpushed commits then become unreachable and
// are collected by gc), its uncommitted and untracked work, and the fact that it existed at
// all. The delete now records a tombstone in the trash, pins the commit with a ref so gc
// cannot take it, and — when the tree is dirty — first folds the working tree into a commit
// of its own. Restoring from the trash, or recreating the folder from the archive, reads the
// tombstone back (RecreateDeleted).

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// DeletedWorktreeRefPrefix is where the pins live. Outside refs/heads and refs/tags, so no
// branch list, push or fetch refspec ever shows them.
const DeletedWorktreeRefPrefix = "refs/af/deleted-worktrees/"

// WorktreeTombstone is the record of one deleted worktree.
type WorktreeTombstone struct {
	// Path is the worktree's absolute path; Name its folder name under ~/repos.
	Path string `json:"path"`
	Name string `json:"name"`
	// Parent is where git runs for the repository the ref lives in: the main working copy's
	// absolute path, or the common git directory of a repository with no working copy of its own
	// (a bare repository, a --separate-git-dir copy).
	Parent string `json:"parent"`
	// Branch is the branch it had checked out, "" when HEAD was detached.
	Branch string `json:"branch,omitempty"`
	// Head is the commit HEAD was on.
	Head string `json:"head"`
	// Snapshot is a commit whose parent is Head and whose tree is the working tree at the
	// delete, untracked files included and ignored files not; "" when the tree was clean.
	Snapshot string `json:"snapshot,omitempty"`
	// Ref pins Snapshot (else Head) against gc; the trash drops it when the entry is purged.
	Ref string `json:"ref,omitempty"`
	// Shelved names the stopped AI sessions the delete moved to the shelf; restoring the
	// entry from the trash takes them off it again.
	Shelved []string `json:"shelved,omitempty"`
	// Creator is the worktree's creator record as stored (a session name, or "-" for a copy no
	// session owned), so a restore keeps who made the copy. Empty when the copy had no record (clients keep their guess); "-" when it had one that no session owns or that could not be read.
	Creator string `json:"creator,omitempty"`
}

// Target is the commit the pin points at: the snapshot when there is one, which keeps Head
// reachable as its parent.
func (t WorktreeTombstone) Target() string {
	if t.Snapshot != "" {
		return t.Snapshot
	}
	return t.Head
}

// snapshotIdentity makes commit-tree independent of the user's git config: a missing
// user.email must not be what stops a delete, and this commit is never pushed.
var snapshotIdentity = []string{
	"GIT_AUTHOR_NAME=Agent Fleet", "GIT_AUTHOR_EMAIL=agent-fleet@localhost",
	"GIT_COMMITTER_NAME=Agent Fleet", "GIT_COMMITTER_EMAIL=agent-fleet@localhost",
}

// PrepareTombstone reads what a delete of the linked worktree dir would lose, snapshotting a
// dirty working tree into a commit. ok is false for a worktree with no commit yet (an unborn
// branch has nothing to pin; its delete proceeds unrecorded). A HEAD that does not resolve is
// taken for unborn only when HEAD is a symbolic ref to a branch git reports as absent: a git that
// fails in the worktree (a broken config.worktree), a missing commit or a half-written branch ref
// (which `git status` reports as "(initial)" too) is an error, or the delete would go on with no
// trash entry.
//
// The snapshot is built in a temporary index, so the worktree's own index — and the shared
// stash stack, which belongs to every session using this repository — are never touched.
func PrepareTombstone(dir, parent string) (t WorktreeTombstone, ok bool, err error) {
	head, err := worktreeHead(dir)
	if err != nil {
		return t, false, err
	}
	if head == "" {
		return t, false, checkUntrackedNestedRepos(dir, head)
	}
	t = WorktreeTombstone{Path: dir, Name: filepath.Base(dir), Parent: parent, Head: head, Creator: worktreeCreatorRaw(dir)}
	if b := GitCurrentBranch(dir); b != "" && b != "(detached)" {
		t.Branch = b
	}
	dirty, err := Run(dir, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=dirty")
	if err != nil {
		return t, false, fmt.Errorf("status: %w", err)
	}
	if dirty == "" {
		return t, true, nil
	}
	snap, err := snapshotWorkingTree(dir, head, t.Name)
	if err != nil {
		return t, false, err
	}
	diff, err := Run(dir, "diff-tree", "-r", "--raw", "-z", "--no-renames", "--diff-filter=AT", head, snap)
	if err != nil {
		return t, false, fmt.Errorf("diff-tree: %w", err)
	}
	if nested := newGitlinks(diff); len(nested) > 0 {
		return t, false, &NestedReposError{Paths: nested}
	}
	t.Snapshot = snap
	return t, true, nil
}

func worktreeHead(dir string) (string, error) {
	head, herr := Run(dir, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if herr == nil && head != "" {
		return head, nil
	}
	if err := confirmUnborn(dir); err != nil {
		return "", fmt.Errorf("HEAD does not name a commit (%v), and the branch is not confirmed unborn: %w", herr, err)
	}
	return "", nil
}

// checkUntrackedNestedRepos uses the same HEAD index as the snapshot. A nested
// repository still counts when it has been staged in the worktree's real index,
// and a submodule tracked in HEAD must pass. Without --directory, git ends only
// untracked repository entries with a slash, including ones with an unborn HEAD.
func checkUntrackedNestedRepos(dir, head string) error {
	indexEnv, cleanup, err := tempSnapshotIndex()
	if err != nil {
		return err
	}
	defer cleanup()
	if head != "" {
		if _, err := runEnv(dir, indexEnv, "read-tree", head); err != nil {
			return fmt.Errorf("read-tree: %w", err)
		}
	}
	out, err := runEnv(dir, indexEnv, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return fmt.Errorf("ls-files: %w", err)
	}
	var paths []string
	for entry := range strings.SplitSeq(out, "\x00") {
		if path, nested := strings.CutSuffix(entry, "/"); nested {
			paths = append(paths, path)
		}
	}
	if head != "" {
		// ls-files omits a repository that replaces a tracked file at the same
		// path. Git reports it as a type change to a gitlink.
		diff, err := runEnv(dir, indexEnv, "diff-files", "--raw", "-z", "--no-renames", "--diff-filter=T")
		if err != nil {
			return fmt.Errorf("diff-files: %w", err)
		}
		paths = append(paths, newGitlinks(diff)...)
	}
	if len(paths) > 0 {
		return &NestedReposError{Paths: paths}
	}
	return nil
}

// confirmUnborn returns nil only when dir's HEAD is a symbolic ref to a branch that does not exist
// and git's status reads the worktree as on an unborn branch. `show-ref --exists` exits 2 for a ref
// that is absent and 1 for one it cannot read (measured with git 2.47: a truncated loose ref), so
// only 2 confirms it; the status must succeed as well, so a worktree git cannot read (a torn index)
// is not deleted unrecorded. The ref name is taken as git prints it, less its line end: a branch
// name may end in a character TrimSpace drops (U+00A0), which would name another branch.
func confirmUnborn(dir string) error {
	raw, err := Cmd(dir, "symbolic-ref", "--quiet", "HEAD").Output()
	ref := strings.TrimSuffix(string(raw), "\n")
	if err != nil || !strings.HasPrefix(ref, "refs/heads/") {
		return fmt.Errorf("HEAD is not a branch: %q, %v", ref, err)
	}
	err = Cmd(dir, "show-ref", "--exists", ref).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 2 {
		return fmt.Errorf("branch %s is not absent: %v", ref, err)
	}
	if st, err := GitStatus(dir); err != nil {
		return fmt.Errorf("status: %w", err)
	} else if !st.Unborn {
		return fmt.Errorf("status does not read branch %s as unborn", ref)
	}
	return nil
}

var uncommittedNestedRe = regexp.MustCompile(`'([^']+)' does not have a commit checked out`)

// NestedReposError refuses a delete whose worktree holds repositories git does not track (a
// clone inside it). `add -A` records such a folder as a gitlink — a commit id whose objects
// live only in that folder's own .git — so the snapshot would bring back an empty directory
// and the delete would lose its contents while claiming to keep them (measured).
type NestedReposError struct{ Paths []string }

func (e *NestedReposError) Error() string {
	return "the worktree holds repositories git does not track, which the trash cannot keep: " + strings.Join(e.Paths, ", ")
}

// IsNestedRepos reports whether err is a NestedReposError.
func IsNestedRepos(err error) bool {
	var n *NestedReposError
	return errors.As(err, &n)
}

// newGitlinks lists entries that gained gitlink mode in a raw, NUL-delimited
// diff without renames. A submodule tracked in HEAD is a gitlink on both sides.
func newGitlinks(diff string) []string {
	var paths []string
	fields := strings.Split(diff, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if modes := strings.Fields(fields[i]); len(modes) >= 2 && modes[0] != ":160000" && modes[1] == "160000" {
			paths = append(paths, fields[i+1])
		}
	}
	return paths
}

func tempSnapshotIndex() (env []string, cleanup func(), err error) {
	tmp, err := os.MkdirTemp("", "af-snapshot-")
	if err != nil {
		return nil, nil, err
	}
	return []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}, func() { _ = os.RemoveAll(tmp) }, nil
}

func snapshotWorkingTree(dir, head, name string) (string, error) {
	env, cleanup, err := tempSnapshotIndex()
	if err != nil {
		return "", err
	}
	defer cleanup()
	// LC_ALL=C: uncommittedNestedRe reads git's English stderr, which a localized git would
	// translate.
	env = append(append(env, "LC_ALL=C"), snapshotIdentity...)
	run := func(args ...string) (string, error) {
		cmd := Cmd(dir, args...)
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				// A nested repository with no commit yet cannot even become a gitlink:
				// `add -A` stops with "'x/' does not have a commit checked out" (measured).
				// Same refusal as a nested repository that has one.
				if m := uncommittedNestedRe.FindAllStringSubmatch(string(ee.Stderr), -1); len(m) > 0 {
					var paths []string
					for _, g := range m {
						paths = append(paths, strings.TrimSuffix(g[1], "/"))
					}
					return "", &NestedReposError{Paths: paths}
				}
				err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
			}
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run("read-tree", head); err != nil {
		return "", err
	}
	if _, err := run("add", "-A"); err != nil {
		return "", err
	}
	tree, err := run("write-tree")
	if err != nil {
		return "", err
	}
	return run("commit-tree", tree, "-p", head, "-m", "Uncommitted work of "+name+" when it was deleted")
}

// PinDeletedWorktree points ref at t's target in the parent repository.
func PinDeletedWorktree(t WorktreeTombstone) error {
	if !strings.HasPrefix(t.Ref, DeletedWorktreeRefPrefix) {
		return fmt.Errorf("not a deleted-worktree ref: %q", t.Ref)
	}
	if out, err := Combined(t.Parent, "update-ref", t.Ref, t.Target()); err != nil {
		return fmt.Errorf("update-ref: %v: %s", err, out)
	}
	return nil
}

// UnpinDeletedWorktree drops the pin. Best-effort: a parent that is gone took the ref with it.
func UnpinDeletedWorktree(t WorktreeTombstone) {
	if !strings.HasPrefix(t.Ref, DeletedWorktreeRefPrefix) || !IsRepositoryHome(t.Parent) {
		return
	}
	_ = Cmd(t.Parent, "update-ref", "-d", t.Ref).Run()
}
