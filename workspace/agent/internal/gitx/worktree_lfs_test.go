package gitx

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// lfsReportLog is the rows as the member would see them: one per folder.
type lfsReportLog struct {
	mu   sync.Mutex
	rows map[string]LFSIncompleteError
}

func (l *lfsReportLog) set(dir string, r *LFSIncompleteError) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.rows, dir)
	if r != nil {
		if l.rows == nil {
			l.rows = map[string]LFSIncompleteError{}
		}
		l.rows[dir] = *r
	}
}

func (l *lfsReportLog) take() map[string]LFSIncompleteError {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.rows
	l.rows = nil
	return out
}

var lfsReports lfsReportLog

// lfsClone clones an lfsRemote leaving every file a pointer, so that a worktree has to fetch
// them. It returns the remote and the clone.
func lfsClone(t *testing.T) (src, dir string) {
	t.Helper()
	src = lfsRemote(t)
	dir = filepath.Join(ReposRoot(), "app")
	if err := os.MkdirAll(ReposRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_LFS_SKIP_SMUDGE", "1")
	runIntegrationGit(t, ReposRoot(), "clone", "file://"+src, dir)
	if err := os.Unsetenv("GIT_LFS_SKIP_SMUDGE"); err != nil {
		t.Fatal(err)
	}
	lfsReports.take()
	return src, dir
}

func loseLFSObject(t *testing.T, repo, content string) {
	t.Helper()
	if err := os.Remove(lfsObject(repo, content)); err != nil {
		t.Fatal(err)
	}
}

func assertPointer(t *testing.T, path string) {
	t.Helper()
	if !isLFSPointer(filepath.Dir(path), filepath.Base(path)) {
		b, _ := os.ReadFile(path)
		t.Errorf("%s = %q, want a pointer", filepath.Base(path), b)
	}
}

func assertOneReport(t *testing.T, dir string, files ...string) {
	t.Helper()
	got := lfsReports.take()
	r, ok := got[dir]
	if !ok || len(got) != 1 {
		t.Fatalf("reports = %+v, want one for %s", got, dir)
	}
	if r.Count != len(files) || !slices.Equal(r.Files, files) {
		t.Errorf("report = %+v, want %v", r, files)
	}
	if r.Detail == "" {
		t.Error("Detail is empty: the row would not say why")
	}
}

func TestWorktreeKeepsPointersForAMissingLFSObject(t *testing.T) {
	for _, tc := range []struct{ name, base, newBranch, want string }{
		{"new branch", "main", "work", "work"},
		{"new branch from HEAD", "", "work", "work"},
		{"existing branch", "old", "", "old"},
		{"branch only on the remote", "far", "", "far"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, parent := lfsClone(t)
			runIntegrationGit(t, parent, "branch", "old")
			runIntegrationGit(t, src, "branch", "far")
			runIntegrationGit(t, parent, "fetch")
			loseLFSObject(t, src, "b.bin")

			dir, created, err := EnsureWorktreeNew(parent, tc.base, tc.newBranch, "")
			if err != nil || !created {
				t.Fatalf("EnsureWorktreeNew = %q, %v, %v", dir, created, err)
			}
			assertFile(t, filepath.Join(dir, "a.bin"), "a.bin")
			assertFile(t, filepath.Join(dir, "c d.bin"), "c d.bin")
			assertPointer(t, filepath.Join(dir, "b.bin"))
			if out, err := Run(dir, "status", "--porcelain"); err != nil || out != "" {
				t.Errorf("status = %q (%v), want a clean tree", out, err)
			}
			if got := GitCurrentBranch(dir); got != tc.want {
				t.Errorf("branch = %q, want %q", got, tc.want)
			}
			assertOneReport(t, dir, "b.bin")
		})
	}
}

func TestWorktreeWithEveryLFSObjectReportsNothing(t *testing.T) {
	_, parent := lfsClone(t)
	dir, err := EnsureWorktree(parent, "main", "work", "")
	if err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dir, "b.bin"), "b.bin")
	if got := lfsReports.take(); len(got) != 0 {
		t.Errorf("reports = %+v, want none", got)
	}
}

// failingFilter makes every checkout of a *.x file fail, and branch main of parent holds one,
// so an add fails after git has made the branch.
func failingFilter(t *testing.T, src, parent string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(src, ".gitattributes"), []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n*.x filter=boom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f.x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "boom")
	runIntegrationGit(t, parent, "pull")
	runIntegrationGit(t, parent, "config", "filter.boom.smudge", "false")
	runIntegrationGit(t, parent, "config", "filter.boom.required", "true")
}

func TestFailedWorktreeAddLeavesNoNewBranch(t *testing.T) {
	for _, tc := range []struct {
		name, base, newBranch string
		missingLFS            bool
	}{
		{"new branch", "main", "work", false},
		{"branch only on the remote", "far", "", false},
		// The LFS retry fails too: it was not only LFS.
		{"new branch, missing object too", "main", "work", true},
		{"branch only on the remote, missing object too", "far", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, parent := lfsClone(t)
			failingFilter(t, src, parent)
			runIntegrationGit(t, src, "branch", "far")
			runIntegrationGit(t, parent, "fetch")
			if tc.missingLFS {
				loseLFSObject(t, src, "b.bin")
			}
			branch := tc.newBranch
			if branch == "" {
				branch = tc.base
			}

			dir, _, err := EnsureWorktreeNew(parent, tc.base, tc.newBranch, "")
			if err == nil {
				t.Fatalf("EnsureWorktreeNew = %q, want an error", dir)
			}
			if branchExists(parent, branch) {
				t.Errorf("branch %q was left behind", branch)
			}
			_, wt, _ := WorktreeTarget(parent, branch)
			if _, err := os.Stat(wt); !os.IsNotExist(err) {
				t.Errorf("%s was left behind (%v)", wt, err)
			}
			if got := lfsReports.take(); len(got) != 0 {
				t.Errorf("reports = %+v, want none", got)
			}
		})
	}
}

func TestFailedWorktreeAddKeepsAnEarlierBranch(t *testing.T) {
	for _, tc := range []struct{ name, base, newBranch string }{
		{"checked out by the add", "old", ""},
		{"same name as the new branch", "main", "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, parent := lfsClone(t)
			failingFilter(t, src, parent)
			runIntegrationGit(t, parent, "branch", "old")
			before := GitBranchSHA(parent, "old")
			if _, _, err := EnsureWorktreeNew(parent, tc.base, tc.newBranch, ""); err == nil {
				t.Fatal("want an error")
			}
			if got := GitBranchSHA(parent, "old"); got != before {
				t.Errorf("branch old = %q, want %q", got, before)
			}
		})
	}
}

// git keeps the worktree when a post-checkout hook fails, so the branch is held by it.
func TestFailedPostCheckoutHookLeavesNoNewBranch(t *testing.T) {
	_, parent := lfsClone(t)
	hook := filepath.Join(parent, ".git", "hooks", "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := EnsureWorktreeNew(parent, "main", "work", ""); err == nil {
		t.Fatal("want an error")
	}
	_, wt, _ := WorktreeTarget(parent, "work")
	if _, err := os.Stat(wt); !os.IsNotExist(err) || branchExists(parent, "work") {
		t.Errorf("left behind: folder %v, branch %v", err, branchExists(parent, "work"))
	}
}

func TestRecreateKeepsPointersForAMissingLFSObject(t *testing.T) {
	for _, source := range []string{RecreateLocal, RecreateRemote, RecreateMerged, RecreateNew} {
		t.Run(source, func(t *testing.T) {
			src, parent := lfsClone(t)
			c := RecreateCandidate{Source: source, Branch: "gone", SHA: GitBranchSHA(parent, "main")}
			switch source {
			case RecreateLocal:
				runIntegrationGit(t, parent, "branch", "gone")
			case RecreateRemote:
				runIntegrationGit(t, src, "branch", "gone")
				runIntegrationGit(t, parent, "fetch")
				c.Ref = "origin/gone"
			case RecreateNew:
				c.SHA, c.Ref = "", "main"
			}
			loseLFSObject(t, src, "b.bin")
			dir := filepath.Join(ReposRoot(), "app@gone")
			if err := RecreateWorktreeAt(parent, dir, c, ""); err != nil {
				t.Fatal(err)
			}
			assertFile(t, filepath.Join(dir, "a.bin"), "a.bin")
			assertPointer(t, filepath.Join(dir, "b.bin"))
			assertOneReport(t, dir, "b.bin")
		})
	}
}

// The recorded uncommitted work is laid over the checkout with the smudge on, which fails on
// an object nobody has, here one of a file the work turned back to an older version.
func TestRecreateDeletedLaysWorkOverPointers(t *testing.T) {
	src, parent := lfsClone(t)
	old := GitBranchSHA(parent, "main")
	if err := os.WriteFile(filepath.Join(src, "b.bin"), []byte("b2"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "commit", "-am", "b2")
	runIntegrationGit(t, parent, "pull")
	head := GitBranchSHA(parent, "main")
	loseLFSObject(t, src, "b.bin") // the old version only
	dir := filepath.Join(ReposRoot(), "app@gone")
	c := RecreateCandidate{Source: RecreateDeleted, Branch: "gone", SHA: head, Snapshot: old}
	if err := RecreateWorktreeAt(parent, dir, c, ""); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dir, "a.bin"), "a.bin")
	assertPointer(t, filepath.Join(dir, "b.bin"))
	got := lfsReports.take()
	if r, ok := got[dir]; !ok || !slices.Equal(r.Files, []string{"b.bin"}) {
		t.Errorf("reports = %+v, want one naming b.bin", got)
	}
}

// A file the recorded work changed is content, not a pointer, though git-lfs calls it not
// checked out.
func TestRecreateReportLeavesOutChangedFiles(t *testing.T) {
	src, parent := lfsClone(t)
	head := GitBranchSHA(parent, "main")
	runIntegrationGit(t, src, "checkout", "-b", "snap")
	if err := os.WriteFile(filepath.Join(src, "a.bin"), []byte("changed a"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "commit", "-am", "snap")
	runIntegrationGit(t, parent, "fetch")
	snap, err := Run(parent, "rev-parse", "origin/snap")
	if err != nil {
		t.Fatal(err)
	}
	loseLFSObject(t, src, "b.bin")
	dir := filepath.Join(ReposRoot(), "app@gone")
	c := RecreateCandidate{Source: RecreateDeleted, Branch: "gone", SHA: head, Snapshot: snap}
	if err := RecreateWorktreeAt(parent, dir, c, ""); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dir, "a.bin"), "changed a")
	assertOneReport(t, dir, "b.bin")
}

// The remote moved on to a commit with an object nobody has: the fast-forward of the new copy
// stops part way unless it is finished past the smudge.
func TestFastForwardOfANewWorktreePastAMissingLFSObject(t *testing.T) {
	for _, way := range []string{"new branch", "existing branch", "commit"} {
		t.Run(way, func(t *testing.T) {
			src, parent := lfsClone(t)
			base, nb := "main", "work"
			if way != "new branch" {
				base, nb = "old", ""
				runIntegrationGit(t, src, "branch", "old")
				runIntegrationGit(t, parent, "fetch")
				runIntegrationGit(t, parent, "branch", "--track", "old", "origin/old")
				runIntegrationGit(t, src, "checkout", "old")
			}
			for _, n := range []string{"d.bin", "e.bin"} {
				if err := os.WriteFile(filepath.Join(src, n), []byte(n), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			runIntegrationGit(t, src, "add", "-A")
			runIntegrationGit(t, src, "commit", "-m", "more")
			loseLFSObject(t, src, "d.bin")

			dir, err := EnsureWorktree(parent, base, nb, "")
			if err != nil {
				t.Fatal(err)
			}
			tip, err := Run(src, "rev-parse", "HEAD")
			if err != nil {
				t.Fatal(err)
			}
			switch way {
			case "new branch":
				FastForwardNewWorktreeToOrigin(dir, base, true)
			case "existing branch":
				FastForwardWorktree(dir, true)
			case "commit":
				runIntegrationGit(t, parent, "fetch")
				if err := FastForwardToCommit(dir, tip, true); err != nil {
					t.Fatal(err)
				}
			}
			if got, _ := Run(dir, "rev-parse", "HEAD"); got != tip {
				t.Errorf("HEAD = %s, want %s", got, tip)
			}
			assertPointer(t, filepath.Join(dir, "d.bin"))
			assertFile(t, filepath.Join(dir, "e.bin"), "e.bin")
			if out, err := Run(dir, "status", "--porcelain"); err != nil || out != "" {
				t.Errorf("status = %q (%v), want a clean tree", out, err)
			}
			assertOneReport(t, dir, "d.bin")
		})
	}
}

// A copy the caller did not just make is never reset.
func TestFastForwardOfAnOlderWorktreeIsNotReset(t *testing.T) {
	src, parent := lfsClone(t)
	dir, err := EnsureWorktree(parent, "main", "work", "")
	if err != nil {
		t.Fatal(err)
	}
	head, _ := Run(dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(src, "d.bin"), []byte("d.bin"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "more")
	loseLFSObject(t, src, "d.bin")
	runIntegrationGit(t, parent, "fetch")
	tip, _ := Run(parent, "rev-parse", "origin/main")
	stayed := func(how string) {
		t.Helper()
		if got, _ := Run(dir, "rev-parse", "HEAD"); got != head {
			t.Errorf("%s: HEAD moved to %s", how, got)
		}
		// A checkout git gave up on leaves what it had written: drop it before the next one.
		runIntegrationGit(t, dir, "reset", "-q", "--hard")
		runIntegrationGit(t, dir, "clean", "-qfd")
	}
	if err := FastForwardToCommit(dir, tip, false); err == nil {
		t.Fatal("want git's error")
	}
	stayed("to the commit")
	runIntegrationGit(t, dir, "branch", "--set-upstream-to=origin/main")
	FastForwardWorktree(dir, false)
	stayed("pull")
	FastForwardNewWorktreeToOrigin(dir, "main", false)
	stayed("pull from the base")
}

// Another request puts a worktree on the branch at the same path between this add's branch
// and its copy: the failure takes neither away.
func TestFailedWorktreeAddLeavesAnothersCopy(t *testing.T) {
	_, parent := lfsClone(t)
	_, wt, _ := WorktreeTarget(parent, "work")
	beforeCopyAdd = func() { runIntegrationGit(t, parent, "worktree", "add", wt, "work") }
	t.Cleanup(func() { beforeCopyAdd = func() {} })
	if _, _, err := EnsureWorktreeNew(parent, "main", "work", ""); err == nil {
		t.Fatal("want an error")
	}
	if got := GitCurrentBranch(wt); got != "work" {
		t.Errorf("the other copy is on %q, want work", got)
	}
}

// Adds of one branch wait for each other, whatever the folder, so a cleanup never takes a
// branch another one is about to check out.
func TestWorktreeAddsOfOneBranchAreSerialised(t *testing.T) {
	_, parent := lfsClone(t)
	_, wt, _ := WorktreeTarget(parent, "work")
	// The second asks from another working copy of the same repository.
	linked := wt + "-linked"
	runIntegrationGit(t, parent, "worktree", "add", "-q", "--detach", linked)
	second := make(chan error, 1)
	beforeCopyAdd = func() {
		beforeCopyAdd = func() {} // the second add comes through here too
		go func() {
			_, err := addWorktree(linked, wt+"-other", worktreeSpec{checkout: "work"})
			second <- err
		}()
		select {
		case err := <-second:
			t.Errorf("the second add ran inside the first: %v", err)
		case <-time.After(time.Second):
		}
	}
	t.Cleanup(func() { beforeCopyAdd = func() {} })
	if _, _, err := EnsureWorktreeNew(parent, "main", "work", ""); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err == nil {
		t.Error("the second add checked the branch out twice")
	}
}

// A failed hook's ignored output keeps the copy, which a plain remove would delete.
func TestFailedPostCheckoutHookKeepsIgnoredFiles(t *testing.T) {
	_, parent := lfsClone(t)
	if err := os.WriteFile(filepath.Join(parent, ".git", "info", "exclude"), []byte("local.conf\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(parent, ".git", "hooks", "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho x > local.conf\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err := EnsureWorktreeNew(parent, "main", "work", "")
	if err == nil || !strings.Contains(err.Error(), "is still there") {
		t.Fatalf("err = %v, want one saying the copy stays", err)
	}
	_, wt, _ := WorktreeTarget(parent, "work")
	assertFile(t, filepath.Join(wt, "local.conf"), "x\n")
	if !branchExists(parent, "work") {
		t.Error("the branch of the copy that stays is gone")
	}
}

// git cannot write the upstream and the recreate fails: the branch it had made goes too.
func TestFailedUpstreamLeavesNoNewBranch(t *testing.T) {
	src, parent := lfsClone(t)
	runIntegrationGit(t, src, "branch", "gone")
	runIntegrationGit(t, parent, "fetch")
	if err := os.WriteFile(filepath.Join(parent, ".git", "config.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	c := RecreateCandidate{Source: RecreateRemote, Branch: "gone", Ref: "origin/gone", SHA: GitBranchSHA(parent, "main")}
	if err := RecreateWorktreeAt(parent, filepath.Join(ReposRoot(), "app@gone"), c, ""); err == nil {
		t.Fatal("want an error")
	}
	if branchExists(parent, "gone") {
		t.Error("the branch was left behind")
	}
}

// A file only the recorded work has, whose object nobody holds, is in no commit git-lfs lists.
func TestRecreateReportsASnapshotOnlyPointer(t *testing.T) {
	src, parent := lfsClone(t)
	head := GitBranchSHA(parent, "main")
	runIntegrationGit(t, src, "checkout", "-b", "snap")
	if err := os.WriteFile(filepath.Join(src, "only.bin"), []byte("only"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "snap")
	runIntegrationGit(t, parent, "fetch")
	snap, err := Run(parent, "rev-parse", "origin/snap")
	if err != nil {
		t.Fatal(err)
	}
	loseLFSObject(t, src, "only")
	dir := filepath.Join(ReposRoot(), "app@gone")
	c := RecreateCandidate{Source: RecreateDeleted, Branch: "gone", SHA: head, Snapshot: snap}
	if err := RecreateWorktreeAt(parent, dir, c, ""); err != nil {
		t.Fatal(err)
	}
	assertPointer(t, filepath.Join(dir, "only.bin"))
	got := lfsReports.take()
	if r, ok := got[dir]; !ok || !slices.Equal(r.Files, []string{"only.bin"}) {
		t.Errorf("reports = %+v, want one naming only.bin", got)
	}
}

// The row follows the copy: a later commit that drops the file, or a new copy at the path,
// takes it away.
func TestLFSReportFollowsTheCopy(t *testing.T) {
	src, parent := lfsClone(t)
	obj := lfsObject(src, "b.bin")
	if err := os.Rename(obj, obj+".away"); err != nil {
		t.Fatal(err)
	}
	dir, err := EnsureWorktree(parent, "main", "work", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := lfsReports.take(); len(got) != 1 {
		t.Fatalf("reports = %+v, want one", got)
	} else {
		lfsReports.set(dir, &LFSIncompleteError{Count: 1})
	}
	runIntegrationGit(t, src, "rm", "-q", "b.bin")
	runIntegrationGit(t, src, "commit", "-m", "drop")
	FastForwardNewWorktreeToOrigin(dir, "main", true)
	if got := lfsReports.take(); len(got) != 0 {
		t.Errorf("reports = %+v, want none once the file is gone", got)
	}

	lfsReports.set(dir, &LFSIncompleteError{Count: 1})
	runIntegrationGit(t, parent, "pull") // so the next copy has no pointer whichever main it is made from
	runIntegrationGit(t, parent, "worktree", "remove", "--force", dir)
	if _, err := EnsureWorktree(parent, "main", "again", "work"); err != nil {
		t.Fatal(err)
	}
	if got := lfsReports.take(); len(got) != 0 {
		t.Errorf("reports = %+v, want the earlier copy's row gone", got)
	}
}

// pointerWorktreeBehind makes a worktree whose remote moved on to a file nobody can serve, and
// returns it with the tip, fetched.
func pointerWorktreeBehind(t *testing.T) (dir, tip string) {
	t.Helper()
	src, parent := lfsClone(t)
	if err := os.WriteFile(filepath.Join(src, "note.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "note")
	runIntegrationGit(t, parent, "pull")
	dir, err := EnsureWorktree(parent, "main", "work", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"d.bin", "e.bin"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, "a.bin"), []byte("a2"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "more")
	loseLFSObject(t, src, "d.bin")
	runIntegrationGit(t, parent, "fetch")
	tip, err = Run(parent, "rev-parse", "origin/main")
	if err != nil {
		t.Fatal(err)
	}
	return dir, tip
}

// A change in the copy that the fast-forward has no business with survives it.
func TestFastForwardPastAMissingObjectKeepsOtherChanges(t *testing.T) {
	dir, tip := pointerWorktreeBehind(t)
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("local"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := FastForwardToCommit(dir, tip, true); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dir, "note.txt"), "local")
	assertFile(t, filepath.Join(dir, "a.bin"), "a2")
	assertPointer(t, filepath.Join(dir, "d.bin"))
	if out, err := Run(dir, "status", "--porcelain"); err != nil || out != "M note.txt" {
		t.Errorf("status = %q (%v), want only the local change", out, err)
	}
}

// A change the failing checkout would have met half way: staged to the incoming content and
// then edited again. git merges it as it would without LFS, and the edit stays.
func TestFastForwardPastAMissingObjectKeepsAStagedAndEditedFile(t *testing.T) {
	dir, tip := pointerWorktreeBehind(t)
	runIntegrationGit(t, dir, "checkout", tip, "--", "a.bin")
	if err := os.WriteFile(filepath.Join(dir, "a.bin"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := FastForwardToCommit(dir, tip, true); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(dir, "a.bin"), "mine")
	assertPointer(t, filepath.Join(dir, "d.bin"))
}

// The same with the upstream git sets by itself.
func TestFailedDefaultUpstreamLeavesNoNewBranch(t *testing.T) {
	_, parent := lfsClone(t)
	runIntegrationGit(t, parent, "config", "branch.autoSetupMerge", "always")
	if err := os.WriteFile(filepath.Join(parent, ".git", "config.lock"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := addWorktree(parent, filepath.Join(ReposRoot(), "app@nw"), worktreeSpec{newBranch: "nw", from: "main"}); err == nil {
		t.Fatal("want an error")
	}
	if branchExists(parent, "nw") {
		t.Error("the branch was left behind")
	}
}

// A link a failed hook left is work like any other file.
func TestFailedPostCheckoutHookKeepsAnIgnoredLink(t *testing.T) {
	_, parent := lfsClone(t)
	if err := os.WriteFile(filepath.Join(parent, ".git", "info", "exclude"), []byte("local.conf\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(parent, ".git", "hooks", "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nln -s /etc/hostname local.conf\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, _, err := EnsureWorktreeNew(parent, "main", "work", "")
	if err == nil || !strings.Contains(err.Error(), "is still there") {
		t.Fatalf("err = %v, want one saying the copy stays", err)
	}
	_, wt, _ := WorktreeTarget(parent, "work")
	if _, err := os.Lstat(filepath.Join(wt, "local.conf")); err != nil {
		t.Error(err)
	}
}

// A listed path can be a link; reading through one to a FIFO would never return.
func TestLFSPointerCheckDoesNotFollowALink(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("fifo", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() { done <- isLFSPointer(dir, "link") }()
	select {
	case got := <-done:
		if got {
			t.Error("a link to a FIFO is not a pointer")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on the FIFO")
	}
}

// Somebody else's branch of the same name at the same commit: the add that loses keeps it.
func TestLosingBranchCreationDeletesNothing(t *testing.T) {
	_, parent := lfsClone(t)
	runIntegrationGit(t, parent, "branch", "shared", "main")
	for _, track := range []string{"", "--track", "--no-track"} {
		// existed is false: the other request's branch appeared after the caller looked.
		if _, err := makeWorktreeBranch(parent, worktreeSpec{newBranch: "shared", from: "main", track: track}, false); err == nil {
			t.Fatalf("%q: want an error", track)
		}
		if !branchExists(parent, "shared") {
			t.Fatalf("%q: the branch is gone", track)
		}
	}
}

// A branch git made from a remote's goes with a failed add, however the remote and the place
// it is tracked are named.
func TestFailedWorktreeAddDropsTheBranchGitMade(t *testing.T) {
	for name, refspec := range map[string]string{
		"a slash in the remote's name": "+refs/heads/*:refs/remotes/team/origin/*",
		"tracked outside refs/remotes": "+refs/heads/*:refs/tracking/team/*",
	} {
		t.Run(name, func(t *testing.T) {
			src, parent := lfsClone(t)
			runIntegrationGit(t, src, "branch", "far")
			runIntegrationGit(t, parent, "remote", "add", "team/origin", src)
			runIntegrationGit(t, parent, "config", "remote.team/origin.fetch", refspec)
			runIntegrationGit(t, parent, "config", "remote.origin.fetch", "+refs/heads/main:refs/remotes/origin/main")
			runIntegrationGit(t, parent, "fetch", "-q", "team/origin")
			failingHook(t, parent, "exit 1")
			_, wt, _ := WorktreeTarget(parent, "far")
			if _, err := addWorktree(parent, wt, worktreeSpec{checkout: "far"}); err == nil {
				t.Fatal("want an error")
			}
			if _, err := os.Stat(wt); err == nil {
				t.Error("the copy is still there")
			}
			if branchExists(parent, "far") {
				t.Error("the branch was left behind")
			}
		})
	}
}

// Another request makes the branch git would have made from a remote's: it is that request's.
func TestFailedWorktreeAddKeepsABranchMadeMeanwhile(t *testing.T) {
	src, parent := lfsClone(t)
	runIntegrationGit(t, src, "branch", "far")
	runIntegrationGit(t, parent, "fetch", "-q")
	failingHook(t, parent, "exit 1")
	beforeCopyAdd = func() {
		if !GitCreateBranch(parent, "far", "origin/far") { // what restoring an archive does
			t.Error("the rival branch was not made")
		}
	}
	t.Cleanup(func() { beforeCopyAdd = func() {} })
	_, wt, _ := WorktreeTarget(parent, "far")
	if _, err := addWorktree(parent, wt, worktreeSpec{checkout: "far"}); err == nil {
		t.Fatal("want an error")
	}
	if !branchExists(parent, "far") {
		t.Error("the other request's branch is gone")
	}
}

// A file whose name is not UTF-8 cannot be named from git-lfs's list: the row says so rather
// than nothing, also when another file has the very name the list shows instead.
func TestLFSReportWithANameThatIsNotUTF8(t *testing.T) {
	for name, files := range map[string][]string{
		"alone":                      {"x\xff.bin"},
		"beside the name it becomes": {"x\xff.bin", "x\ufffd.bin"},
	} {
		t.Run(name, func(t *testing.T) {
			src := lfsRemote(t)
			for _, f := range files {
				if err := os.WriteFile(filepath.Join(src, f), []byte("odd"), 0o644); err != nil {
					t.Skipf("the filesystem refuses the name: %v", err)
				}
			}
			runIntegrationGit(t, src, "add", "-A")
			runIntegrationGit(t, src, "commit", "-q", "-m", "odd")
			parent := filepath.Join(ReposRoot(), "app")
			cmd := Cmd("", "clone", "-q", "file://"+src, parent)
			cmd.Env = append(cmd.Env, "GIT_LFS_SKIP_SMUDGE=1")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			loseLFSObject(t, src, "odd")
			lfsReports.take()
			dir, err := EnsureWorktree(parent, "main", "work", "")
			if err != nil {
				t.Fatal(err)
			}
			got := lfsReports.take()
			if r, ok := got[dir]; !ok || r.Count != 0 || !strings.Contains(r.Detail, "not UTF-8") {
				t.Errorf("reports = %+v, want one of unknown size saying a name could not be checked", got)
			}
		})
	}
}

// A hook that commits and then fails: the commit is only on the new branch, so both stay.
func TestFailedPostCheckoutHookKeepsItsCommit(t *testing.T) {
	const commit = "git -c user.name=h -c user.email=h@example.invalid commit -q --allow-empty -m hook\nexit 1"
	for name, spec := range map[string]worktreeSpec{
		"a branch git made from a remote's": {checkout: "far"},
		"a new branch":                      {newBranch: "far", from: "main", track: "--no-track"},
	} {
		t.Run(name, func(t *testing.T) {
			src, parent := lfsClone(t)
			runIntegrationGit(t, src, "branch", "far")
			runIntegrationGit(t, parent, "fetch", "-q")
			failingHook(t, parent, commit)
			_, wt, _ := WorktreeTarget(parent, "far")
			_, err := addWorktree(parent, wt, spec)
			if err == nil || !strings.Contains(err.Error(), "is still there") {
				t.Fatalf("err = %v, want one saying the copy stays", err)
			}
			if subject, err := Run(parent, "log", "-1", "--format=%s", "refs/heads/far"); err != nil || subject != "hook" {
				t.Errorf("the hook's commit = %q (%v), want it still on the branch", subject, err)
			}
		})
	}
}

// With reflogs off there is no record of the branch's start, and the oldest entry can be the
// hook's own commit: it is not taken for the start.
func TestFailedPostCheckoutHookKeepsItsCommitWithReflogsOff(t *testing.T) {
	src, parent := lfsClone(t)
	runIntegrationGit(t, src, "branch", "far")
	runIntegrationGit(t, parent, "fetch", "-q")
	runIntegrationGit(t, parent, "config", "core.logAllRefUpdates", "false")
	failingHook(t, parent, "git -c core.logAllRefUpdates=true -c user.name=h -c user.email=h@example.invalid commit -q --allow-empty -m hook\nexit 1")
	_, wt, _ := WorktreeTarget(parent, "far")
	_, err := addWorktree(parent, wt, worktreeSpec{checkout: "far"})
	if err == nil || !strings.Contains(err.Error(), "is kept") {
		t.Fatalf("err = %v, want one saying the branch is kept", err)
	}
	if subject, err := Run(parent, "log", "-1", "--format=%s", "refs/heads/far"); err != nil || subject != "hook" {
		t.Errorf("the hook's commit = %q (%v), want it still on the branch", subject, err)
	}
}

// What a hook says is not git's report of the add.
func TestFailedWorktreeAddIgnoresWhatTheHookSays(t *testing.T) {
	src, parent := lfsClone(t)
	runIntegrationGit(t, src, "branch", "far")
	runIntegrationGit(t, parent, "fetch", "-q")
	failingHook(t, parent, "git branch far\nexit 1")
	_, wt, _ := WorktreeTarget(parent, "far")
	_, err := addWorktree(parent, wt, worktreeSpec{checkout: "far"})
	if err == nil || !strings.Contains(err.Error(), "a branch named 'far' already exists") {
		t.Fatalf("err = %v, want the hook's failure", err)
	}
	if branchExists(parent, "far") {
		t.Error("the branch was left behind")
	}
}

// A tag of the branch's name changes how git prints the branch, not whose copy it is.
func TestFailedWorktreeAddWithATagOfTheSameName(t *testing.T) {
	_, parent := lfsClone(t)
	runIntegrationGit(t, parent, "tag", "conflict")
	failingHook(t, parent, "exit 1")
	_, wt, _ := WorktreeTarget(parent, "conflict")
	if _, _, err := EnsureWorktreeNew(parent, "main", "conflict", ""); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(wt); err == nil {
		t.Error("the copy is still there")
	}
	if branchExists(parent, "conflict") {
		t.Error("the branch was left behind")
	}
}

func failingHook(t *testing.T, parent, body string) {
	t.Helper()
	hook := filepath.Join(parent, ".git", "hooks", "post-checkout")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// A folder of the checkout replaced by a link: nothing behind it is read or listed.
func TestLFSPointerCheckStaysInTheCopy(t *testing.T) {
	out, dir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "old.txt"), []byte("version https://git-lfs.github.com/spec/v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	if !isLFSPointer(out, "old.txt") {
		t.Fatal("the fixture is not a pointer")
	}
	if isLFSPointer(dir, "data/old.txt") {
		t.Error("read through a linked folder")
	}
}

// What the recorded work deleted is not a file of it.
func TestChangedPathsLeavesOutDeletions(t *testing.T) {
	_, parent := lfsClone(t)
	base := GitBranchSHA(parent, "main")
	runIntegrationGit(t, parent, "rm", "-q", "a.bin")
	if err := os.WriteFile(filepath.Join(parent, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, parent, "add", "new.txt")
	runIntegrationGit(t, parent, "commit", "-q", "-m", "snap")
	snap := GitBranchSHA(parent, "main")
	runIntegrationGit(t, parent, "checkout", "-q", base)
	if got := changedPaths(parent, snap); !slices.Equal(got, []string{"new.txt"}) {
		t.Errorf("changedPaths = %v, want [new.txt]", got)
	}
}
