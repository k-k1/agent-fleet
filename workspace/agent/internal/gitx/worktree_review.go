package gitx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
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

// FetchReviewHead fetches the head commit ref (IsReviewHeadRef) names from origin and returns its
// id, a start point for a new branch. still is fetchFromOrigin's.
func FetchReviewHead(dir, ref string, still func() error) (string, error) {
	ref = strings.TrimSpace(ref)
	if !IsReviewHeadRef(ref) {
		return "", fmt.Errorf("not a merge / pull request head: %q", ref)
	}
	return fetchFromOrigin(dir, ref, still)
}

// fetchFromOrigin fetches the commit a full ref of origin is at now. It goes through a ref of this
// call's own: FETCH_HEAD is one file that every fetch in the repository writes, and the empty
// --refmap keeps git from also moving origin's tracking refs, where two fetches at once fail on each
// other's lock. still is asked once the commit is here, before anything is made of it: its error
// means origin is no longer the repository the caller checked.
func fetchFromOrigin(dir, ref string, still func() error) (string, error) {
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	tmp := "refs/agent-fleet/review/" + hex.EncodeToString(id)
	ctx, cancel := context.WithTimeout(context.Background(), worktreeSyncTimeout)
	defer cancel()
	out, err := CmdContext(ctx, dir, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--refmap=", "origin", "+"+ref+":"+tmp).CombinedOutput()
	defer func() { _, _ = Run(dir, "update-ref", "-d", tmp) }()
	if err != nil {
		return "", fmt.Errorf("cannot fetch %s from origin: %v: %s", ref, err, strings.TrimSpace(string(out)))
	}
	if err := still(); err != nil {
		return "", err
	}
	return Run(dir, "rev-parse", "--verify", tmp+"^{commit}")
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
	local := "refs/heads/" + branch
	if !OK(dir, "merge-base", "--is-ancestor", tip, local) && !OK(dir, "merge-base", "--is-ancestor", local, tip) {
		return "", fmt.Errorf("%w: %s", ErrBranchDiverged, branch)
	}
	return tip, nil
}

// FastForwardToCommit moves the branch checked out in dir forward to commit, and does nothing when
// it holds it already. It never drops a commit: a branch that has diverged is ErrBranchDiverged.
func FastForwardToCommit(dir, commit string) error {
	before, _ := Run(dir, "rev-parse", "HEAD")
	if out, err := Combined(dir, "merge", "--ff-only", commit); err != nil {
		return fmt.Errorf("%w: %v: %s", ErrBranchDiverged, err, out)
	}
	if after, _ := Run(dir, "rev-parse", "HEAD"); after != before {
		gitSubmodulesUpdate(dir) // submodule pins differ per commit
	}
	return nil
}
