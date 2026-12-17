package gitx

// Adding a worktree when the server cannot serve one of its Git LFS objects. The smudge filter
// would fail the checkout, git would remove the folder and keep the branch it made, and every
// retry would fail the same way. So the checkouts of a new worktree run with download errors
// skipped: what can be had gets its content, the rest stays as pointers and is reported by
// name. Nothing changes when every object downloads.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// lfsSkipDownloadErrors makes git-lfs write the pointer of an object it cannot download
// instead of failing the checkout. Unlike GIT_LFS_SKIP_SMUDGE it leaves every other file
// with its content.
const lfsSkipDownloadErrors = "GIT_LFS_SKIP_DOWNLOAD_ERRORS=1"

// lfsReportDetailMax bounds the git output carried with a report.
const lfsReportDetailMax = 8 << 10

// lfsSmudgeFailed reports whether git's output says the LFS smudge filter failed on a file,
// which git-lfs also says when it then skips the download.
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

// addRegistry serialises the adds of one branch. A failed add removes the branch it made and
// its copy, which is only safe while no other request can be putting them there.
var addRegistry sync.Map // repo + branch -> *sync.Mutex

// afterWorktreeBranch runs once the branch of a new-branch add exists and before the copy does:
// the window another request can use. Tests plant that rival here; nothing else sets it.
var afterWorktreeBranch = func() {}

// addWorktree runs `git worktree add` at dir, leaving pointers for the LFS objects that cannot
// be downloaded. When it fails, the branch and the copy this call made are taken away again,
// and nothing that was there before is touched. lfsOutput is git's output when the copy was
// made with pointers, else "".
func addWorktree(parent, dir string, s worktreeSpec) (lfsOutput string, err error) {
	branch := cmp.Or(s.newBranch, s.checkout)
	l, _ := addRegistry.LoadOrStore(markKey(parent)+"\x00"+branch, &sync.Mutex{})
	lock := l.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()

	existed := branchExists(parent, branch)
	madeAt := "" // the commit of the branch this call made with `git branch`, so nobody else's
	var args []string
	switch {
	case s.newBranch == "":
		args = []string{"worktree", "add", dir, s.checkout}
	case commitExists(parent, cmp.Or(s.from, "HEAD")):
		// `worktree add -b` runs `git branch` itself; running it here tells a branch made by
		// this call from one another request made first, which a failure must not delete.
		if madeAt, err = makeWorktreeBranch(parent, s, existed); err != nil {
			return "", fmt.Errorf("worktree add: %w", err)
		}
		afterWorktreeBranch()
		args = []string{"worktree", "add", dir, s.newBranch}
	default:
		// No commit to branch from (an empty repository), or a start point only git's own
		// guessing resolves: leave it to git, as there is no checkout to fail on the former.
		args = []string{"worktree", "add"}
		if s.track != "" {
			args = append(args, s.track)
		}
		args = append(args, "-b", s.newBranch, dir)
		if s.from != "" {
			args = append(args, s.from)
		}
	}
	_, statErr := os.Lstat(dir)
	free := errors.Is(statErr, os.ErrNotExist) // what is at dir after a failure is this call's
	out, err := combinedEnv(parent, []string{lfsSkipDownloadErrors}, args...)
	if err == nil {
		if lfsSmudgeFailed(out) {
			return out, nil
		}
		return "", nil
	}
	left := ""
	if !existed {
		left = dropAttempt(parent, dir, branch, madeAt, free)
	}
	return "", fmt.Errorf("worktree add: %v: %s%s", err, out, left)
}

// makeWorktreeBranch makes s.newBranch and returns its commit. git makes the ref before it
// writes the upstream, so a failing `git branch` can leave the branch; existed says it was
// there before this call, and then it stays.
func makeWorktreeBranch(parent string, s worktreeSpec, existed bool) (string, error) {
	args := []string{"branch"}
	if s.track != "" {
		args = append(args, s.track)
	}
	args = append(args, s.newBranch)
	if s.from != "" {
		args = append(args, s.from)
	}
	if out, err := Combined(parent, args...); err != nil {
		if at, e := Run(parent, "rev-parse", "--verify", cmp.Or(s.from, "HEAD")+"^{commit}"); e == nil && !existed {
			dropBranchAt(parent, s.newBranch, at)
		}
		return "", fmt.Errorf("%v: %s", err, out)
	}
	return GitBranchSHA(parent, s.newBranch), nil
}

// dropAttempt takes back what a failed add left: the branch, and the copy git keeps when only
// a post-checkout hook failed. madeAt is "" for a branch git made by guessing from a remote's,
// which goes only while it holds no commit of its own. It returns what to add to the error.
func dropAttempt(parent, dir, branch, madeAt string, free bool) string {
	if madeAt == "" {
		at := GitBranchSHA(parent, branch)
		if at == "" || !atRemoteTip(parent, branch, at) {
			return ""
		}
		madeAt = at
	}
	if _, err := os.Stat(dir); free && err == nil && sameRepoWorktree(parent, dir) && GitCurrentBranch(dir) == branch {
		// Undo keeps a copy holding anything, ignored files and links included: no scratch
		// link has been made yet, so whatever is there is the hook's.
		w := NewWorktree{Parent: parent, Dir: dir, Branch: branch, MadeAt: madeAt, linksAreWork: true}
		if err := w.Undo(); err != nil {
			return fmt.Sprintf(" (the working copy %q made for this attempt is still there: %v)", filepath.Base(dir), err)
		}
	}
	dropBranchAt(parent, branch, madeAt)
	return ""
}

// dropBranchAt deletes branch while it is still at commit at. git refuses one that is checked
// out in another copy.
func dropBranchAt(parent, branch, at string) {
	if at == "" || GitBranchSHA(parent, branch) != at {
		return
	}
	if out, err := Combined(parent, "branch", "-D", branch); err != nil {
		log.Printf("branch %q: left after a failed worktree add: %v: %s", branch, err, out)
	}
}

// atRemoteTip reports whether some remote's branch of the same name is at commit at.
func atRemoteTip(dir, branch, at string) bool {
	out, err := Run(dir, "for-each-ref", "--format=%(objectname)", "refs/remotes/*/"+branch)
	return err == nil && slices.Contains(strings.Fields(out), at)
}

// lfsFallback is what a copy made with pointers is reported from.
type lfsFallback struct {
	output string
	// also names files outside HEAD that can hold a pointer: those of a recorded snapshot.
	also []string
}

// lfsFallbacks remembers the copies that were reported, so a later fast-forward can report
// what they hold then.
var lfsFallbacks sync.Map // folder -> lfsFallback

// forgetLFSPointers drops the report of an earlier copy at dir.
func forgetLFSPointers(dir string) {
	lfsFallbacks.Delete(markKey(dir))
	deps.ReportLFSPointers(dir, nil)
}

// afterFastForward reports dir again when a fast-forward, whose output is out, moved its HEAD:
// it can have left more pointers, or dropped the files that were reported.
func afterFastForward(dir, out string) {
	v, reported := lfsFallbacks.Load(markKey(dir))
	f, _ := v.(lfsFallback)
	if lfsSmudgeFailed(out) {
		f.output = out
	} else if !reported {
		return
	}
	reportLFSPointers(dir, f)
}

// reportLFSPointers tells the member which files of a new copy are still pointers. A report
// with no file left takes the earlier one away, which happens when a failure was transient or
// a later commit dropped the file. When the files cannot be listed it still reports, with no
// names.
func reportLFSPointers(dir string, f lfsFallback) {
	lfsFallbacks.Store(markKey(dir), f)
	all, err := lfsPointerFiles(dir)
	var files []string
	for _, p := range append(all, f.also...) {
		// git-lfs also lists a file whose content was changed as not checked out.
		if !slices.Contains(files, p) && isLFSPointer(filepath.Join(dir, p)) {
			files = append(files, p)
		}
	}
	if err == nil && len(files) == 0 {
		deps.ReportLFSPointers(dir, nil)
		return
	}
	output := f.output
	if err != nil {
		output += fmt.Sprintf("\ncould not list the Git LFS files: %v", err)
	}
	r := &LFSIncompleteError{Files: files, Count: len(files)}
	if len(r.Files) > lfsPointerListMax {
		r.Files = r.Files[:lfsPointerListMax]
	}
	if len(output) > lfsReportDetailMax {
		output = output[len(output)-lfsReportDetailMax:]
	}
	r.Detail = strings.TrimSpace(output)
	deps.ReportLFSPointers(dir, r)
}

// isLFSPointer reports whether the file at path holds an LFS pointer rather than content.
func isLFSPointer(path string) bool {
	const head = "version https://git-lfs.github.com/spec/"
	// Only a regular file: a listed path can be a symlink, and opening one that leads to a
	// FIFO would block.
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, len(head))
	_, err = io.ReadFull(f, b)
	return err == nil && string(b) == head
}
