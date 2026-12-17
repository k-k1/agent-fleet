package gitx

// Adding a worktree when the server cannot serve one of its Git LFS objects. The smudge filter
// fails the checkout, git removes the folder and keeps the branch it made, and every retry
// fails the same way, so no worktree can be made at all. The checkout is then run again with
// download errors skipped: the files that can be had get their content, the rest stay as
// pointers and are reported by name. A checkout that works is left as it was.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// lfsSkipDownloadErrors makes git-lfs write the pointer of an object it cannot download
// instead of failing the checkout. Unlike GIT_LFS_SKIP_SMUDGE it leaves every other file
// with its content.
const lfsSkipDownloadErrors = "GIT_LFS_SKIP_DOWNLOAD_ERRORS=1"

// lfsReportDetailMax bounds the git output carried with a report.
const lfsReportDetailMax = 8 << 10

// lfsSmudgeFailed reports whether git's output says the LFS smudge filter failed a checkout.
// Both messages are looked for: git's is translated by locale, git-lfs's is not.
func lfsSmudgeFailed(out string) bool {
	return strings.Contains(out, "smudge filter lfs failed") || strings.Contains(out, "Smudge error:")
}

// worktreeSpec is what a new worktree checks out.
type worktreeSpec struct {
	// newBranch, when set, is made for the copy at from ("" = the parent's HEAD); track is
	// "--track", "--no-track" or "" for git's default.
	newBranch, from, track string
	// checkout is what the copy holds when newBranch is empty: a branch, or a commit-ish.
	checkout string
}

// addWorktree runs `git worktree add` at dir, which must not exist. When it fails, no branch
// this call made is left behind, and one that was there before is not touched. lfsOutput is
// git's output when the copy was made with LFS pointers, else "".
func addWorktree(parent, dir string, s worktreeSpec) (lfsOutput string, err error) {
	branch := s.newBranch
	if branch == "" {
		branch = s.checkout
	}
	existed := branchExists(parent, branch)
	owned := false // this call made the branch with `git branch`, so nobody else did
	var trackArgs []string
	if s.track != "" {
		trackArgs = []string{s.track}
	}
	var args []string
	switch {
	case s.newBranch == "":
		args = []string{"worktree", "add", dir, s.checkout}
	case commitExists(parent, cmp.Or(s.from, "HEAD")):
		// `worktree add -b` runs `git branch` itself; running it here tells a branch made by
		// this call from one another request made first, which a failure must not delete.
		mk := append(append([]string{"branch"}, trackArgs...), s.newBranch)
		if s.from != "" {
			mk = append(mk, s.from)
		}
		if out, err := Combined(parent, mk...); err != nil {
			return "", fmt.Errorf("worktree add: %v: %s", err, out)
		}
		owned = true
		args = []string{"worktree", "add", dir, s.newBranch}
	default:
		// No commit to branch from (an empty repository), or a start point only git's own
		// guessing resolves: leave it to git, as there is no checkout to fail on the former.
		args = append(append([]string{"worktree", "add"}, trackArgs...), "-b", s.newBranch, dir)
		if s.from != "" {
			args = append(args, s.from)
		}
	}
	out, err := Combined(parent, args...)
	if err != nil && lfsSmudgeFailed(out) && (s.newBranch == "" || branchExists(parent, branch)) {
		// git removed the folder; the branch is there, so the second add only checks it out.
		out, err = combinedEnv(parent, []string{lfsSkipDownloadErrors}, "worktree", "add", dir, branch)
		if err == nil {
			return out, nil
		}
	}
	if err != nil {
		if !existed {
			dropAttemptBranch(parent, dir, branch, owned)
		}
		return "", fmt.Errorf("worktree add: %v: %s", err, out)
	}
	return "", nil
}

// dropAttemptBranch removes the branch a failed add left. git refuses one checked out in
// another copy, and a branch this call did not make with `git branch` (git's guess from a
// remote's) only goes while it holds no commit of its own.
func dropAttemptBranch(parent, dir, branch string, owned bool) {
	if !branchExists(parent, branch) {
		return
	}
	// git keeps the copy when only a post-checkout hook failed. Without --force, anything
	// written there keeps it, and the branch with it.
	if _, err := os.Stat(dir); err == nil && sameRepoWorktree(parent, dir) && GitCurrentBranch(dir) == branch {
		if out, err := Combined(parent, "worktree", "remove", dir); err != nil {
			log.Printf("worktree %s: not removed after a failed add: %v: %s", filepath.Base(dir), err, out)
			return
		}
	}
	flag := "-d"
	if owned {
		flag = "-D"
	}
	if out, err := Combined(parent, "branch", flag, branch); err != nil {
		log.Printf("branch %q: left after a failed worktree add: %v: %s", branch, err, out)
	}
}

// fastForwardPastSmudge moves a copy to tip when the smudge filter broke a fast-forward
// part way, leaving HEAD behind and some of tip's files untracked. It resets hard, so only
// for a copy the caller has just made.
func fastForwardPastSmudge(dir, tip string) error {
	if !OK(dir, "merge-base", "--is-ancestor", "HEAD", tip) {
		return errors.New("not a fast-forward")
	}
	out, err := combinedEnv(dir, []string{lfsSkipDownloadErrors}, "reset", "--hard", tip)
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	reportLFSPointers(dir, out)
	return nil
}

// reportLFSPointers tells the member which files of a new copy are still pointers. Nothing is
// reported when every file has its content, which happens when the first failure was
// transient. When the files cannot be listed it still reports, with no names.
func reportLFSPointers(dir, output string) {
	all, err := lfsPointerFiles(dir)
	var files []string
	for _, f := range all {
		// git-lfs also lists a file whose content was changed as not checked out.
		if isLFSPointer(filepath.Join(dir, f)) {
			files = append(files, f)
		}
	}
	if err == nil && len(files) == 0 {
		return
	}
	if err != nil {
		output += fmt.Sprintf("\ncould not list the Git LFS files: %v", err)
	}
	count := len(files)
	if count > lfsPointerListMax {
		files = files[:lfsPointerListMax]
	}
	if len(output) > lfsReportDetailMax {
		output = output[len(output)-lfsReportDetailMax:]
	}
	deps.ReportLFSPointers(filepath.Base(dir), dir, files, count, strings.TrimSpace(output))
}

// isLFSPointer reports whether the file at path holds an LFS pointer rather than content.
func isLFSPointer(path string) bool {
	const head = "version https://git-lfs.github.com/spec/"
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, len(head))
	_, err = io.ReadFull(f, b)
	return err == nil && string(b) == head
}
