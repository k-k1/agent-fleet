package gitx

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Checking out the source of a merge / pull request for a review. The working copy's origin is the
// repository the request was opened on, so everything is fetched from origin by name: a plain
// `git fetch` takes the current branch's own remote, and a branch name found on any remote is
// good enough for `git worktree add`, which can be a fork's branch of the same name.

// reviewHeadRef is the ref a forge keeps a merge / pull request's head commit under, in the
// repository the request was opened on: GitLab's refs/merge-requests/N/head, and the
// refs/pull/N/head of Gitea, Forgejo and GitHub. It is there whatever repository the source branch is in.
var reviewHeadRef = regexp.MustCompile(`^refs/(?:merge-requests|pull)/[1-9][0-9]{0,9}/head$`)

// IsReviewHeadRef reports whether base names a merge / pull request's head instead of a branch.
func IsReviewHeadRef(base string) bool { return reviewHeadRef.MatchString(strings.TrimSpace(base)) }

// ErrReviewHeadGone is a request's head ref origin does not have. GitLab removes it 14 days after a
// merge request is merged or closed.
var ErrReviewHeadGone = errors.New("origin does not have the request's head")

// errNoRemoteRef is a ref the fetch asked for and origin does not have.
var errNoRemoteRef = errors.New("no such ref")

// FetchReviewHead fetches the head commit ref (IsReviewHeadRef) names from origin and returns its
// id, a start point for a new branch. still is fetchFromOrigin's.
func FetchReviewHead(dir, ref string, still func() error) (string, error) {
	ref = strings.TrimSpace(ref)
	if !IsReviewHeadRef(ref) {
		return "", fmt.Errorf("not a merge / pull request head: %q", ref)
	}
	tip, err := fetchFromOrigin(dir, ref, still)
	if errors.Is(err, errNoRemoteRef) {
		return "", fmt.Errorf("%w: %s", ErrReviewHeadGone, ref)
	}
	return tip, err
}

// fetchFromOrigin fetches the commit a full ref of origin is at now, and writes no ref for it: every
// fetch walks all the refs of the repository, and git dies with "bad object" on one that is deleted
// between its listing and its read (measured on git 2.47: one fetch in five beside a loop that makes
// and deletes refs), so a temporary ref here would fail the other fetches. FETCH_HEAD is no way out:
// it is one file that every fetch in the repository writes. --dry-run --porcelain prints the commit
// instead, and still brings its objects in; the rev-parse at the end fails if a git ever stops doing
// so. The empty --refmap keeps git from moving origin's tracking refs, and fetch.writeCommitGraph=false
// from writing the commit graph a member's configuration may ask for: two fetches at once fail on each
// other's lock in both. --no-recurse-submodules overrides a configuration that would fetch the clone's
// submodules too; the new worktree updates its own. still is asked once the commit is here, before
// anything is made of it: its error means origin is no longer the repository the caller checked.
func fetchFromOrigin(dir, ref string, still func() error) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), worktreeSyncTimeout)
	defer cancel()
	cmd := CmdContext(ctx, dir, "-c", "fetch.writeCommitGraph=false",
		"fetch", "--dry-run", "--porcelain", "--no-tags", "--no-recurse-submodules", "--refmap=", "origin", "+"+ref)
	cmd.Env = append(cmd.Env, "LC_ALL=C") // the message below is read
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && strings.Contains(stderr.String(), "couldn't find remote ref") {
		return "", fmt.Errorf("cannot fetch %s from origin: %w", ref, errNoRemoteRef)
	}
	if err != nil {
		return "", fmt.Errorf("cannot fetch %s from origin: %v: %s", ref, err, strings.TrimSpace(stderr.String()))
	}
	tip := fetchedCommit(string(out))
	if tip == "" {
		// A ref git turns down, such as one of a shallow origin, is only a warning to it.
		return "", fmt.Errorf("cannot fetch %s from origin: git named no commit: %s", ref, strings.TrimSpace(stderr.String()))
	}
	if err := still(); err != nil {
		return "", err
	}
	return Run(dir, "rev-parse", "--verify", tip+"^{commit}")
}

// fetchedCommit is the new object id in the output of `git fetch --porcelain` for a ref fetched into
// none of the repository's: "* <old id> <new id> FETCH_HEAD". "" when no line is one.
func fetchedCommit(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 4 && f[0] == "*" && f[3] == "FETCH_HEAD" {
			return f[2]
		}
	}
	return ""
}

// ErrBranchDiverged is a local branch that holds commits origin's branch of the same name does not,
// while origin's holds some it does not: another remote's branch, or one rewritten on the server.
var ErrBranchDiverged = errors.New("the local branch has diverged from origin's")

// EnsureOriginBranch makes branch a local branch that `git worktree add` can check out, and returns
// the commit origin's branch is at now. Without a local branch it is created there, tracking origin.
// An existing one is only checked, never moved: until it is checked out nobody guards it, and a
// commit made on it meanwhile would be lost. The caller moves it in the new worktree
// (FastForwardToCommit). A failed fetch is an error even when an older origin/<branch> is known, and
// so is a diverged local branch (ErrBranchDiverged): either would start the review on other commits
// than the request's. still is fetchFromOrigin's.
func EnsureOriginBranch(dir, branch string, still func() error) (tip string, err error) {
	branch = strings.TrimSpace(branch)
	if !ValidBranchName(dir, branch) {
		return "", fmt.Errorf("not a branch name: %q", branch)
	}
	if tip, err = fetchFromOrigin(dir, "refs/heads/"+branch, still); err != nil {
		return "", err
	}
	if !branchExists(dir, branch) {
		tracking := "refs/remotes/origin/" + branch
		_, _ = Run(dir, "update-ref", tracking, tip)
		if _, err := Combined(dir, "branch", "--track", branch, tracking); err != nil {
			// A clone that fetches a single branch has no refspec to track this one by. Another
			// create can also have made the branch first; it is then checked like any other.
			if out, err := Combined(dir, "branch", "--no-track", branch, tip); err != nil && !branchExists(dir, branch) {
				return "", fmt.Errorf("cannot create the branch %s: %v: %s", branch, err, out)
			}
		}
	}
	apart, err := diverged(dir, "refs/heads/"+branch, tip)
	if err != nil {
		return "", err
	}
	if apart {
		return "", fmt.Errorf("%w: %s", ErrBranchDiverged, branch)
	}
	return tip, nil
}

// diverged reports whether neither of two commits holds the other. A question git could not answer
// is an error: the caller tells the member to rename or delete a branch on a true.
func diverged(dir, a, b string) (bool, error) {
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		_, err := Run(dir, "merge-base", "--is-ancestor", pair[0], pair[1])
		var exit *exec.ExitError
		switch {
		case err == nil:
			return false, nil
		case !errors.As(err, &exit) || exit.ExitCode() != 1:
			return false, fmt.Errorf("cannot compare %s with %s: %w", a, b, err)
		}
	}
	return true, nil
}

// FetchOriginBranch returns the commit origin's branch (a name, or a full ref) is at now, for a
// launch that must not take it from a remote changed meanwhile; "" when origin has no such branch
// or cannot be asked, which leaves the launch where it starts without it. Only still's error is
// returned. Unlike a pull, it moves nothing that is checked out: the caller applies the commit.
func FetchOriginBranch(dir, branch string, still func() error) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" || branch == "(detached)" || strings.HasPrefix(branch, "-") {
		return "", nil
	}
	ref := branch
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + branch
	}
	var refused error
	tip, err := fetchFromOrigin(dir, ref, func() error { refused = still(); return refused })
	if refused != nil {
		return "", refused
	}
	if err != nil {
		log.Printf("%s: not brought up to origin's %s: %v", filepath.Base(dir), ref, err)
		return "", nil
	}
	if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		if tracking := "refs/remotes/origin/" + name; OK(dir, "show-ref", "--verify", "--quiet", tracking) {
			_, _ = Run(dir, "update-ref", tracking, tip) // what a pull would have left there
		}
	}
	return tip, nil
}

// UpstreamBranch is the remote and the ref the local branch follows, both "" when it follows none.
func UpstreamBranch(dir, branch string) (remote, ref string) {
	remote, _ = Run(dir, "config", "--get", "branch."+branch+".remote")
	ref, _ = Run(dir, "config", "--get", "branch."+branch+".merge")
	if remote == "" || ref == "" {
		return "", ""
	}
	return remote, ref
}

// FastForwardToCommit moves the branch checked out in dir forward to commit, and does nothing when
// it holds it already. It never drops a commit: a branch that has diverged is ErrBranchDiverged,
// and any other failure is git's own. fresh is as in FastForwardWorktree.
func FastForwardToCommit(dir, commit string, fresh bool) error {
	before, _ := Run(dir, "rev-parse", "HEAD")
	var env []string
	if fresh {
		env = []string{lfsSkipDownloadErrors}
	}
	out, err := combinedEnv(dir, env, "merge", "--ff-only", commit)
	if err != nil {
		if apart, cmpErr := diverged(dir, "HEAD", commit); cmpErr == nil && apart {
			return ErrBranchDiverged
		}
		return fmt.Errorf("cannot fast-forward to origin's commit: %v: %s", err, out)
	}
	if after, _ := Run(dir, "rev-parse", "HEAD"); after != before {
		afterFastForward(dir, out)
		gitSubmodulesUpdate(dir) // submodule pins differ per commit
	}
	return nil
}

// NewWorktree is a worktree a create has just added.
type NewWorktree struct {
	Parent, Dir string
	// Branch is the branch it was added on.
	Branch string
	// MadeAt is the commit Branch was made at when the create made it too, "" for a branch that
	// was there before.
	MadeAt string
	// linksAreWork keeps a copy holding an ignored link: set while no scratch link of the
	// Agent's can be there.
	linksAreWork bool
	// owner is the repository's entry for the worktree, nil when it is not held.
	owner *worktreeOwner
}

// Close lets go of what is held for Undo, which afterwards has only Parent to go by.
func (w *NewWorktree) Close() {
	w.owner.close()
	w.owner = nil
}

// Head is the commit the worktree is at, read past a repository moved since it was added.
func (w NewWorktree) Head() (string, error) {
	o, err := w.owned()
	if err != nil {
		return "", err
	}
	return Run(w.Dir, o.args("rev-parse", "HEAD")...)
}

// Undo removes the worktree when its create cannot use it, so the branch it has checked out is free
// for the next try. The copy is visible from the moment it exists: one that was switched, committed
// to or written in since is somebody's work, and stays. An ignored file counts, which `git worktree
// remove` would delete without asking. The branch stays too, even when the create made it: another
// create can check it out as soon as the copy is gone, and nothing keeps a delete from taking it
// away under that one. The error says why the copy stays.
//
// The parent can have been moved since, and another repository can be at its path: the copy is then
// removed through the repository that was seen to own it when it was added, wherever that is now.
func (w NewWorktree) Undo() error {
	o, err := w.owned()
	if err != nil {
		return err
	}
	if ref, err := Run(w.Dir, o.args("symbolic-ref", "HEAD")...); err != nil || ref != "refs/heads/"+w.Branch {
		return fmt.Errorf("the working copy is no longer on %q", w.Branch)
	}
	if w.MadeAt != "" {
		if at, err := Run(w.Dir, o.args("rev-parse", "HEAD")...); err != nil || at != w.MadeAt {
			return fmt.Errorf("the branch %q has moved", w.Branch)
		}
	}
	left, err := Cmd(w.Dir, o.args("status", "--porcelain", "-z", "--ignored", "--untracked-files=normal")...).Output()
	if err != nil {
		return fmt.Errorf("cannot read its status: %w", err)
	}
	for _, entry := range strings.Split(strings.TrimRight(string(left), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		// The build directories a new worktree gets on the scratch disk are links: no file is lost
		// with one.
		if name, ignored := strings.CutPrefix(entry, "!! "); ignored && !w.linksAreWork {
			if fi, err := os.Lstat(filepath.Join(w.Dir, name)); err == nil && fi.Mode()&os.ModeSymlink != 0 {
				continue
			}
		}
		return errors.New("it holds files")
	}
	parent := w.Parent
	remove := func() (string, error) { return Combined(w.Parent, "worktree", "remove", w.Dir) }
	if o != nil {
		parent, remove = o.repo(), o.remove
	}
	l := parentLock(parent)
	l.RLock()
	out, err := remove()
	l.RUnlock()
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}
