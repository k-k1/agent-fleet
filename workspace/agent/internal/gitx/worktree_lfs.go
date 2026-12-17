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
	"unicode/utf8"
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

// beforeCopyAdd runs once addWorktree has looked at the branch and before it adds the copy:
// the window another request can use. Tests plant that rival here; nothing else sets it.
var beforeCopyAdd = func() {}

// addWorktree runs `git worktree add` at dir, leaving pointers for the LFS objects that cannot
// be downloaded. When it fails, the branch and the copy this call made are taken away again,
// and nothing that was there before is touched. lfsOutput is git's output when the copy was
// made with pointers, else "".
func addWorktree(parent, dir string, s worktreeSpec) (lfsOutput string, err error) {
	branch := cmp.Or(s.newBranch, s.checkout)
	// By the shared git directory: parent can be any working copy of the repository.
	repo := cmp.Or(commonGitDir(parent), markKey(parent))
	l, _ := addRegistry.LoadOrStore(repo+"\x00"+branch, &sync.Mutex{})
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
	env := []string{lfsSkipDownloadErrors}
	if madeAt == "" && !existed {
		env = append(env, "LC_ALL=C") // git may make the branch: its report of that is read below
	}
	beforeCopyAdd()
	_, statErr := os.Lstat(dir)
	free := errors.Is(statErr, os.ErrNotExist) // what is at dir after a failure is this call's
	out, err := combinedEnv(parent, env, args...)
	if err == nil {
		if lfsSmudgeFailed(out) {
			return out, nil
		}
		return "", nil
	}
	left := ""
	if madeAt == "" && !existed && addMadeBranch(out, branch) {
		if madeAt = bornAt(parent, branch); madeAt == "" {
			left = fmt.Sprintf(" (the branch %q made for this attempt is kept: git recorded no start for it)", branch)
		}
	}
	if !existed && madeAt != "" {
		left = dropAttempt(parent, dir, branch, madeAt, free)
	}
	return "", fmt.Errorf("worktree add: %v: %s%s", err, out, left)
}

// makeWorktreeBranch makes s.newBranch and returns its commit. git makes the ref before it
// writes the upstream, so a failing `git branch` can leave the branch behind; it goes unless
// git says the name was taken, or existed says it was there before this call.
func makeWorktreeBranch(parent string, s worktreeSpec, existed bool) (string, error) {
	args := []string{"branch"}
	if s.track != "" {
		args = append(args, s.track)
	}
	args = append(args, s.newBranch)
	if s.from != "" {
		args = append(args, s.from)
	}
	if out, err := combinedEnv(parent, []string{"LC_ALL=C"}, args...); err != nil {
		if !existed && !branchTaken(out, s.newBranch) {
			dropBranchAt(parent, s.newBranch, GitBranchSHA(parent, s.newBranch))
		}
		return "", fmt.Errorf("%v: %s", err, out)
	}
	return GitBranchSHA(parent, s.newBranch), nil
}

// branchTaken reports whether git, run with LC_ALL=C, turned down making branch because
// somebody else had made it: found before, or between its look and its write.
func branchTaken(out, branch string) bool {
	return strings.Contains(out, "a branch named '"+branch+"' already exists") ||
		strings.Contains(out, "reference already exists")
}

// addMadeBranch reports whether `git worktree add`, run with LC_ALL=C, made branch itself, as
// it does from a remote's of the same name. git's own report is the only proof: the commit and
// the upstream of a branch somebody else makes at the same moment look the same.
func addMadeBranch(out, branch string) bool {
	// Only what git said before a post-checkout hook could say anything: the checkout ends
	// with this line, and a hook can print any of the others.
	git, _, _ := strings.Cut(out, "\nHEAD is now at ")
	return strings.Contains(git, "Preparing worktree (new branch '"+branch+"')") && !branchTaken(git, branch)
}

// bornAt is the commit branch was made at, from the reflog entry of its creation: by the time
// a failed add returns, a post-checkout hook can have committed on it. "" when git kept no
// such entry; the oldest one can then be a later write, by a hook that turned reflogs on.
func bornAt(dir, branch string) string {
	out, err := Run(dir, "log", "-g", "--format=%H %gs", "refs/heads/"+branch, "--")
	lines := strings.Split(out, "\n")
	at, subject, _ := strings.Cut(lines[len(lines)-1], " ")
	if err != nil || !strings.HasPrefix(subject, "branch: Created from ") {
		return ""
	}
	return at
}

// dropAttempt takes back what a failed add left of the branch this call made at madeAt: the
// branch, and the copy git keeps when only a post-checkout hook failed. It returns what to add
// to the error.
func dropAttempt(parent, dir, branch, madeAt string, free bool) string {
	if _, err := os.Stat(dir); free && err == nil && sameRepoWorktree(parent, dir) && onBranch(dir, branch) {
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

// onBranch reports whether dir has branch checked out. By the full ref: git shortens it to
// "heads/<branch>" when a tag has the same name.
func onBranch(dir, branch string) bool {
	ref, err := Run(dir, "symbolic-ref", "HEAD")
	return err == nil && ref == "refs/heads/"+branch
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
	unsure := false
	// git-lfs's JSON cannot carry a name that is not UTF-8: it comes with U+FFFD in it, which
	// finds no file, or finds another one of that very name.
	for _, p := range all {
		unsure = unsure || strings.ContainsRune(p, utf8.RuneError)
	}
	for _, p := range append(all, f.also...) {
		// git-lfs also lists a file whose content was changed as not checked out.
		if !slices.Contains(files, p) && isLFSPointer(dir, p) {
			files = append(files, p)
		}
	}
	if err == nil && len(files) == 0 && !unsure {
		deps.ReportLFSPointers(dir, nil)
		return
	}
	output := f.output
	if err != nil {
		output += fmt.Sprintf("\ncould not list the Git LFS files: %v", err)
	} else if unsure {
		output += "\nsome Git LFS file names are not UTF-8 and could not be checked"
	}
	r := &LFSIncompleteError{Files: files, Count: len(files)}
	if unsure {
		r.Count = 0 // how many there are is not known
	}
	if len(r.Files) > lfsPointerListMax {
		r.Files = r.Files[:lfsPointerListMax]
	}
	if len(output) > lfsReportDetailMax {
		output = output[len(output)-lfsReportDetailMax:]
	}
	r.Detail = strings.TrimSpace(output)
	deps.ReportLFSPointers(dir, r)
}

// isLFSPointer reports whether name, a path under dir, is a regular file holding an LFS
// pointer. No link on the way is followed: a listed path can have been replaced by one that
// leads out of the copy, or to a FIFO whose open would block.
func isLFSPointer(dir, name string) bool {
	const head = "version https://git-lfs.github.com/spec/"
	path := dir
	parts := strings.Split(name, "/")
	for i, part := range parts {
		path = filepath.Join(path, part)
		fi, err := os.Lstat(path)
		if err != nil || (i < len(parts)-1 && !fi.IsDir()) || (i == len(parts)-1 && !fi.Mode().IsRegular()) {
			return false
		}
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
