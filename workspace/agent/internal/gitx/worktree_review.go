package gitx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
// id, a start point for a new branch. The commit goes through a ref of this call's own:
// FETCH_HEAD is one file that every fetch in the repository writes.
func FetchReviewHead(dir, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if !IsReviewHeadRef(ref) {
		return "", fmt.Errorf("not a merge / pull request head: %q", ref)
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	tmp := "refs/agent-fleet/review/" + hex.EncodeToString(id)
	ctx, cancel := context.WithTimeout(context.Background(), worktreeSyncTimeout)
	defer cancel()
	out, err := CmdContext(ctx, dir, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "origin", "+"+ref+":"+tmp).CombinedOutput()
	defer func() { _, _ = Run(dir, "update-ref", "-d", tmp) }()
	if err != nil {
		return "", fmt.Errorf("cannot fetch %s from origin: %v: %s", ref, err, strings.TrimSpace(string(out)))
	}
	return Run(dir, "rev-parse", "--verify", tmp+"^{commit}")
}

// EnsureOriginBranch makes branch a local branch that `git worktree add` can check out, taken from
// origin when there is no local one, and tracking it. A local branch is left as it is.
func EnsureOriginBranch(dir, branch string) error {
	branch = strings.TrimSpace(branch)
	if !ValidBranchName(dir, branch) {
		return fmt.Errorf("not a branch name: %q", branch)
	}
	if branchExists(dir, branch) {
		return nil
	}
	tracking := "refs/remotes/origin/" + branch
	ctx, cancel := context.WithTimeout(context.Background(), worktreeSyncTimeout)
	defer cancel()
	out, err := CmdContext(ctx, dir, "fetch", "--quiet", "--no-tags", "origin", "+refs/heads/"+branch+":"+tracking).CombinedOutput()
	if err != nil && !refExists(dir, tracking) {
		return fmt.Errorf("cannot fetch the branch %s from origin: %v: %s", branch, err, strings.TrimSpace(string(out)))
	}
	if _, err := Combined(dir, "branch", "--track", branch, tracking); err == nil {
		return nil
	}
	// A clone that fetches a single branch has no refspec to track this one by.
	if out, err := Combined(dir, "branch", "--no-track", branch, tracking); err != nil {
		return fmt.Errorf("cannot create the branch %s: %v: %s", branch, err, out)
	}
	return nil
}
