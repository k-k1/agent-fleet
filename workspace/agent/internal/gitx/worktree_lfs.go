package gitx

// Adding a worktree when the server cannot serve one of its Git LFS objects. The smudge filter
// fails the checkout, git removes the folder and keeps the branch it made, and every retry
// fails the same way, so no worktree can be made at all. The checkout is then run again with
// download errors skipped: the files that can be had get their content, the rest stay as
// pointers and are reported by name. A checkout that works is left as it was.

import (
	"bytes"
	"cmp"
	"context"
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

// addRegistry serialises the adds into one folder. A failed add removes what it made there,
// which is only safe while no other request can put a worktree at the same path.
var addRegistry sync.Map // folder -> *sync.Mutex

// afterWorktreeBranch runs once the branch of a new-branch add exists and before the copy does:
// the window another request can use. Tests plant that rival here; nothing else sets it.
var afterWorktreeBranch = func() {}

// addWorktree runs `git worktree add` at dir. When it fails, the branch and the copy this call
// made are taken away again, and nothing that was there before is touched. lfsOutput is git's
// output when the copy was made with LFS pointers, else "".
func addWorktree(parent, dir string, s worktreeSpec) (lfsOutput string, err error) {
	l, _ := addRegistry.LoadOrStore(markKey(dir), &sync.Mutex{})
	lock := l.(*sync.Mutex)
	lock.Lock()
	defer lock.Unlock()

	branch := s.newBranch
	if branch == "" {
		branch = s.checkout
	}
	existed := branchExists(parent, branch)
	madeAt := "" // the commit of the branch this call made with `git branch`, so nobody else's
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
		if madeAt, err = makeWorktreeBranch(parent, s); err != nil {
			return "", fmt.Errorf("worktree add: %w", err)
		}
		afterWorktreeBranch()
		args = []string{"worktree", "add", dir, s.newBranch}
	default:
		// No commit to branch from (an empty repository), or a start point only git's own
		// guessing resolves: leave it to git, as there is no checkout to fail on the former.
		args = append(append([]string{"worktree", "add"}, trackArgs...), "-b", s.newBranch, dir)
		if s.from != "" {
			args = append(args, s.from)
		}
	}
	_, statErr := os.Lstat(dir)
	free := errors.Is(statErr, os.ErrNotExist) // what is at dir after a failure is this call's
	out, err := Combined(parent, args...)
	if err != nil && lfsSmudgeFailed(out) && (s.newBranch == "" || branchExists(parent, branch)) {
		// git removed the folder; the branch is there, so the second add only checks it out.
		out, err = combinedEnv(parent, []string{lfsSkipDownloadErrors}, "worktree", "add", dir, branch)
		if err == nil {
			return out, nil
		}
	}
	if err == nil {
		return "", nil
	}
	left := ""
	if !existed {
		left = dropAttempt(parent, dir, branch, madeAt, free)
	}
	return "", fmt.Errorf("worktree add: %v: %s%s", err, out, left)
}

// makeWorktreeBranch makes s.newBranch and returns its commit. The upstream is set in a second
// step: `git branch --track` that cannot write it exits non-zero with the branch already made.
func makeWorktreeBranch(parent string, s worktreeSpec) (string, error) {
	args := []string{"branch"}
	if s.track != "" {
		args = append(args, "--no-track")
	}
	args = append(args, s.newBranch)
	if s.from != "" {
		args = append(args, s.from)
	}
	if out, err := Combined(parent, args...); err != nil {
		return "", fmt.Errorf("%v: %s", err, out)
	}
	at := GitBranchSHA(parent, s.newBranch)
	if s.track == "--track" {
		if out, err := Combined(parent, "branch", "--set-upstream-to="+s.from, s.newBranch); err != nil {
			dropBranchAt(parent, s.newBranch, at)
			return "", fmt.Errorf("%v: %s", err, out)
		}
	}
	return at, nil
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
		// Undo keeps a copy holding anything, ignored files included, which a plain
		// `git worktree remove` would delete.
		if err := (NewWorktree{Parent: parent, Dir: dir, Branch: branch, MadeAt: madeAt}).Undo(); err != nil {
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

// fastForwardPastSmudge redoes a fast-forward the smudge filter broke part way, which leaves
// HEAD behind and some of tip's files written. Only the paths that differ between HEAD and tip
// are put back, which git had found unchanged before it wrote any, so other changes in the copy
// survive. Still only for a copy the caller has just made. ctx bounds the second merge.
func fastForwardPastSmudge(ctx context.Context, dir, tip string) error {
	if !OK(dir, "merge-base", "--is-ancestor", "HEAD", tip) {
		return errors.New("not a fast-forward")
	}
	if err := putBackCheckout(dir, tip); err != nil {
		return err
	}
	var out bytes.Buffer
	if err := Stream(ctx, &out, dir, []string{lfsSkipDownloadErrors}, "merge", "--ff-only", tip); err != nil {
		if back := putBackCheckout(dir, tip); back != nil {
			log.Printf("worktree %s: not put back after a failed fast-forward: %v", filepath.Base(dir), back)
		}
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(out.String()))
	}
	reportLFSPointers(dir, lfsFallback{output: out.String()})
	return nil
}

// putBackCheckout returns the paths that differ between HEAD and tip to HEAD's state.
func putBackCheckout(dir, tip string) error {
	raw, err := Cmd(dir, "diff", "--name-status", "-z", "--no-renames", "HEAD", tip, "--").Output()
	if err != nil {
		return err
	}
	var tracked []string
	fields := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, path := fields[i], fields[i+1]
		if status != "A" {
			tracked = append(tracked, path)
			continue
		}
		full := filepath.Join(dir, path)
		if fi, err := os.Lstat(full); err == nil && !fi.IsDir() {
			if err := os.Remove(full); err != nil {
				return err
			}
		}
	}
	if len(tracked) == 0 {
		return nil
	}
	cmd := Cmd(dir, "--literal-pathspecs", "restore", "--source=HEAD", "--worktree", "--pathspec-from-file=-", "--pathspec-file-nul")
	cmd.Env = append(cmd.Env, lfsSkipDownloadErrors)
	cmd.Stdin = strings.NewReader(strings.Join(tracked, "\x00"))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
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

// refreshLFSPointers reports dir again after its HEAD moved.
func refreshLFSPointers(dir string) {
	if f, ok := lfsFallbacks.Load(markKey(dir)); ok {
		reportLFSPointers(dir, f.(lfsFallback))
	}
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
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, len(head))
	_, err = io.ReadFull(f, b)
	return err == nil && string(b) == head
}
