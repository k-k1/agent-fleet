package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func foreignGitDirEnv(t *testing.T) (home string, srv *httptest.Server) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	mux := trashMux()
	mux.HandleFunc("GET /cleanup/archives", handleListCleanupArchives)
	mux.HandleFunc("DELETE /cleanup/archives/{id}", handlePurgeCleanupArchive)
	mux.HandleFunc("GET /repos/{name}/recreate", handleRecreatePlan)
	mux.HandleFunc("POST /repos/{name}/recreate", handleRecreateWorktree)
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return home, srv
}

// withoutWorkingCopyLayouts are the repositories with no working copy of their own, each with a
// worktree at ~/repos/app@wt on branch temp/wt. gitRun is the common git directory, where git runs
// for the repository.
var withoutWorkingCopyLayouts = []struct {
	name   string
	layout func(t *testing.T, home string) (gitRun, wt string)
}{
	{"bare repository", func(t *testing.T, home string) (string, string) {
		seed := filepath.Join(home, "seed")
		gitInit(t, seed)
		bare := filepath.Join(home, "store", "app.git")
		gitAt(t, home, "clone", "-q", "--bare", seed, bare)
		wt := filepath.Join(home, "repos", "app@wt")
		gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
		return bare, wt
	}},
	{"separate git dir", func(t *testing.T, home string) (string, string) {
		main := filepath.Join(home, "repos", "app")
		gitDir := filepath.Join(home, "gitdirs", "app.git")
		if err := os.MkdirAll(main, 0o755); err != nil || os.MkdirAll(filepath.Dir(gitDir), 0o755) != nil {
			t.Fatal("mkdir")
		}
		gitAt(t, main, "init", "-q", "-b", "main", "--separate-git-dir", gitDir)
		gitAt(t, main, "commit", "-q", "--allow-empty", "-m", "init")
		wt := filepath.Join(home, "repos", "app@wt")
		gitAt(t, main, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
		return gitDir, wt
	}},
}

// deleteForeignWorktree force-deletes the dirty worktree wt (after checking a plain delete is
// refused for its uncommitted file) and returns its trash entry, which records the common git
// directory gitRun as the place git runs for the repository and pins the work there.
func deleteForeignWorktree(t *testing.T, srv *httptest.Server, gitRun, wt string) cleanupManifest {
	t.Helper()
	var body struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/"+filepath.Base(wt), nil, http.StatusConflict, &body)
	if body.Error.Code != "worktree_dirty" {
		t.Fatalf("delete of a dirty worktree answered %+v, want worktree_dirty", body.Error)
	}
	if _, err := os.Stat(filepath.Join(wt, "wip.txt")); err != nil {
		t.Fatalf("the dirty worktree was touched: %v", err)
	}
	do(t, srv, "DELETE", "/repos/"+filepath.Base(wt)+"?force=true", nil, http.StatusOK, nil)
	if _, err := os.Stat(wt); err == nil {
		t.Fatal("the worktree folder is still there")
	}
	if list := gitAt(t, gitRun, "worktree", "list", "--porcelain"); strings.Contains(list, filepath.Base(wt)) {
		t.Fatalf("the worktree is still registered:\n%s", list)
	}
	arcs := worktreeArchives(t, srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil {
		t.Fatalf("archives = %+v", arcs)
	}
	real, err := filepath.EvalSymlinks(gitRun)
	if err != nil {
		t.Fatal(err)
	}
	if tomb := arcs[0].Worktree; tomb.Parent != real || tomb.Snapshot == "" {
		t.Fatalf("tombstone = %+v, want parent %s and a snapshot", tomb, real)
	}
	gitAt(t, gitRun, "rev-parse", "--verify", "--quiet", arcs[0].Worktree.Ref)
	return arcs[0]
}

// A linked worktree whose repository has no working copy of its own (a bare repository, a
// --separate-git-dir copy not called .git) is deleted from the Console like any other worktree:
// git runs in the common git directory, which holds the trash entry's pin, and the trash puts the
// worktree back there with its uncommitted work and its sessions. It used to be refused with a 409,
// because nothing knew where git could run, where the entry would live or what to mark.
func TestDeleteAndRestoreAWorktreeOfARepositoryWithoutAWorkingCopy(t *testing.T) {
	for _, tc := range withoutWorkingCopyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			gitRun, wt := tc.layout(t, home)
			session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
			arc := deleteForeignWorktree(t, srv, gitRun, wt)
			if m, ok := session.ReadMeta("aibare01"); !ok || !m.Archived {
				t.Fatalf("the stopped session was not shelved: meta=%+v ok=%v", m, ok)
			}

			do(t, srv, "POST", "/cleanup/archives/"+arc.ID+"/restore", nil, http.StatusOK, nil)
			if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
				t.Fatalf("the uncommitted file did not come back: %q, %v", got, err)
			}
			if b := strings.TrimSpace(gitAt(t, wt, "rev-parse", "--abbrev-ref", "HEAD")); b != "temp/wt" {
				t.Fatalf("the worktree came back on %q, want temp/wt", b)
			}
			if list := gitAt(t, gitRun, "worktree", "list", "--porcelain"); !strings.Contains(list, "app@wt") {
				t.Fatalf("the worktree is not registered again:\n%s", list)
			}
			if m, ok := session.ReadMeta("aibare01"); !ok || m.Archived {
				t.Fatalf("the worktree's AI session did not come back from the shelf: meta=%+v ok=%v", m, ok)
			}
		})
	}
}

// The archive's "Recreate working copy" offers the delete's own candidate for such a worktree and
// brings its uncommitted work back. A bare repository is named after no folder in ~/repos, so its
// common git directory comes from the trash entry; a --separate-git-dir repository is found at its
// working copy, which the entry's common git directory is matched against.
func TestRecreateAWorktreeOfARepositoryWithoutAWorkingCopyFromItsTrashEntry(t *testing.T) {
	for _, tc := range withoutWorkingCopyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			gitRun, wt := tc.layout(t, home)
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
			deleteForeignWorktree(t, srv, gitRun, wt)
			var plan recreatePlan
			do(t, srv, "GET", "/repos/app@wt/recreate", nil, http.StatusOK, &plan)
			if len(plan.Candidates) == 0 || plan.Candidates[0].Source != gitx.RecreateDeleted || plan.Candidates[0].Branch != "temp/wt" {
				t.Fatalf("plan = %+v, want the delete's own candidate first", plan)
			}
			do(t, srv, "POST", "/repos/app@wt/recreate", recreateReq{Source: gitx.RecreateDeleted, Branch: "temp/wt"}, http.StatusCreated, nil)
			if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
				t.Fatalf("the uncommitted file did not come back: %q, %v", got, err)
			}
		})
	}
}

// Purging the trash entry drops its pin from the common git directory, so gc may collect the
// snapshot. The pin used to be dropped only where a folder with .git held it.
func TestPurgingTheTrashEntryOfAWorktreeWithoutAWorkingCopyDropsItsPin(t *testing.T) {
	for _, tc := range withoutWorkingCopyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			gitRun, wt := tc.layout(t, home)
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
			arc := deleteForeignWorktree(t, srv, gitRun, wt)
			do(t, srv, "DELETE", "/cleanup/archives/"+arc.ID, nil, http.StatusOK, nil)
			if err := exec.Command("git", "-C", gitRun, "rev-parse", "--verify", "--quiet", arc.Worktree.Ref).Run(); err == nil {
				t.Fatalf("the pin %s is still there after the purge", arc.Worktree.Ref)
			}
		})
	}
}

// A bare repository's HEAD names a branch no worktree has checked out, and git lets a worktree
// take it: a worktree on that branch is put back on it, not refused as if the bare repository
// held it.
func TestRestoreAWorktreeOnTheBranchABareRepositorysHEADNames(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	bare := filepath.Join(home, "store", "app.git")
	gitAt(t, home, "clone", "-q", "--bare", seed, bare)
	if b := strings.TrimSpace(gitAt(t, bare, "rev-parse", "--abbrev-ref", "HEAD")); b != "main" {
		t.Fatalf("the bare repository's HEAD is %q, want main", b)
	}
	wt := filepath.Join(home, "repos", "app@wt")
	gitAt(t, bare, "worktree", "add", "-q", wt, "main")
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	do(t, srv, "DELETE", "/repos/app@wt?force=true", nil, http.StatusOK, nil)
	arcs := worktreeArchives(t, srv)
	if len(arcs) != 1 {
		t.Fatalf("archives = %+v", arcs)
	}
	do(t, srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if b := strings.TrimSpace(gitAt(t, wt, "rev-parse", "--abbrev-ref", "HEAD")); b != "main" {
		t.Fatalf("the worktree came back on %q, want main", b)
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file did not come back: %q, %v", got, err)
	}
}

// A bare repository kept as ~/repos/app/.git is the one such layout the delete always handled: its
// worktrees are deleted from ~/repos/app, where the trash and the recreate flow look for the
// repository, and come back from the trash with their uncommitted work and sessions.
func TestDeleteAndRestoreAWorktreeOfABareRepositoryCalledDotGit(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	app := filepath.Join(home, "repos", "app")
	bare := filepath.Join(app, ".git")
	gitAt(t, home, "clone", "-q", "--bare", seed, bare)
	wt := filepath.Join(home, "repos", "app@wt")
	gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
	if !gitx.IsLinkedWorktree(wt) {
		t.Fatal("the fixture's worktree is not read as a linked worktree")
	}
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})

	if code := httpStatus(t, srv, "DELETE", "/repos/"+filepath.Base(wt), nil); code != http.StatusConflict {
		t.Fatalf("delete of a dirty worktree = %d, want 409 (worktree_dirty)", code)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("the dirty worktree was removed: %v", err)
	}
	do(t, srv, "DELETE", "/repos/"+filepath.Base(wt)+"?force=true", nil, http.StatusOK, nil)
	if _, err := os.Stat(wt); err == nil {
		t.Fatal("the worktree folder is still there")
	}
	if list := gitAt(t, bare, "worktree", "list", "--porcelain"); strings.Contains(list, "app@wt") {
		t.Fatalf("the worktree is still registered:\n%s", list)
	}
	arcs := worktreeArchives(t, srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil {
		t.Fatalf("archives = %+v", arcs)
	}
	if m, ok := session.ReadMeta("aibare01"); !ok || !m.Archived {
		t.Fatalf("the stopped session was not shelved: meta=%+v ok=%v", m, ok)
	}

	do(t, srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file did not come back: %q, %v", got, err)
	}
	if m, ok := session.ReadMeta("aibare01"); !ok || m.Archived {
		t.Fatalf("the worktree's AI session did not come back from the shelf: meta=%+v ok=%v", m, ok)
	}
}

// A link in the repositories folder to a worktree of such a repository deletes the worktree it
// points at, as a link to any linked worktree does: the dirty refusal first, then with force a
// trash entry under the worktree's own path that brings it back.
func TestDeletingALinkToAWorktreeWithoutAWorkingCopyDeletesTheWorktree(t *testing.T) {
	for _, tc := range withoutWorkingCopyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			gitRun, wt := tc.layout(t, home)
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
			session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})
			tmuxSays(t, tmuxNoServer)
			alias := filepath.Join(home, "repos", "wtalias")
			if err := os.Symlink(wt, alias); err != nil {
				t.Fatal(err)
			}

			if got := errCodeOf(t, srv, "DELETE", "/repos/wtalias", http.StatusConflict); got != errCodeWorktreeDirty {
				t.Fatalf("delete of a link to a dirty worktree = %q, want %q", got, errCodeWorktreeDirty)
			}
			if _, err := os.Lstat(alias); err != nil {
				t.Fatalf("the refused delete removed the link: %v", err)
			}
			do(t, srv, "DELETE", "/repos/wtalias?force=true", nil, http.StatusOK, nil)
			if _, err := os.Stat(wt); err == nil {
				t.Fatal("the worktree folder is still there")
			}
			if list := gitAt(t, gitRun, "worktree", "list", "--porcelain"); strings.Contains(list, "app@wt") {
				t.Fatalf("the worktree is still registered:\n%s", list)
			}
			if m, ok := session.ReadMeta("aibare01"); !ok || !m.Archived {
				t.Fatalf("the worktree's session was not shelved: meta=%+v ok=%v", m, ok)
			}
			arcs := worktreeArchives(t, srv)
			if len(arcs) != 1 || arcs[0].Worktree == nil || !gitx.IsReposEntryPath(arcs[0].Worktree.Path, "app@wt") {
				t.Fatalf("archives = %+v, want one under the worktree's own entry", arcs)
			}

			do(t, srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
			if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
				t.Fatalf("the uncommitted file did not come back: %q, %v", got, err)
			}
			if m, ok := session.ReadMeta("aibare01"); !ok || m.Archived {
				t.Fatalf("the worktree's session did not come back from the shelf: meta=%+v ok=%v", m, ok)
			}
		})
	}
}

// A worktree of such a repository outside the repositories folder could not be restored from the
// trash, so a link to it is refused and both are left as they are.
func TestDeletingALinkToAForeignWorktreeOutsideTheReposFolderIsRefused(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	bare := filepath.Join(home, "store", "app.git")
	gitAt(t, home, "clone", "-q", "--bare", seed, bare)
	wt := filepath.Join(home, "elsewhere", "app@wt")
	gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
	alias := filepath.Join(home, "repos", "wtalias")
	if err := os.MkdirAll(filepath.Dir(alias), 0o755); err != nil || os.Symlink(wt, alias) != nil {
		t.Fatal("link")
	}
	if got := errCodeOf(t, srv, "DELETE", "/repos/wtalias?force=true", http.StatusConflict); got != "delete_failed" {
		t.Fatalf("= %q, want delete_failed", got)
	}
	if _, err := os.Lstat(alias); err != nil {
		t.Fatalf("the link is gone: %v", err)
	}
	if list := gitAt(t, bare, "worktree", "list", "--porcelain"); !strings.Contains(list, "app@wt") {
		t.Fatalf("the worktree was deregistered:\n%s", list)
	}
}

// A link to such a worktree whose git stops answering is not removed as a link alone, and the
// worktree is not taken for a plain folder: the delete asks to retry.
func TestDeletingALinkToAForeignWorktreeWhenGitStopsAnsweringAsksToRetry(t *testing.T) {
	for _, tc := range withoutWorkingCopyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			_, wt := tc.layout(t, home)
			alias := filepath.Join(home, "repos", "wtalias")
			if err := os.Symlink(wt, alias); err != nil {
				t.Fatal(err)
			}
			path := os.Getenv("PATH")
			empty := t.TempDir()
			restore := gitx.SetDeleteStepHook(func(step, dir string) {
				if step == "pre-gate" {
					_ = os.Setenv("PATH", empty)
				}
			})
			defer restore()
			code := httpStatus(t, srv, "DELETE", "/repos/wtalias?force=true", nil)
			_ = os.Setenv("PATH", path)
			if code != http.StatusServiceUnavailable {
				t.Fatalf("delete with git gone = %d, want 503", code)
			}
			if _, err := os.Lstat(alias); err != nil {
				t.Fatalf("the link is gone: %v", err)
			}
			if !gitx.IsGitRepo(wt) {
				t.Fatal("the worktree is gone")
			}
		})
	}
}

// A link classified as one to a worktree whose repository no longer registers it by the time the
// delete is decided is left whole: taken for a plain folder, the worktree would be removed with its
// uncommitted file and no trash entry.
func TestDeletingALinkToAForeignWorktreeDeregisteredMidwayRemovesNothing(t *testing.T) {
	for _, tc := range withoutWorkingCopyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			gitRun, wt := tc.layout(t, home)
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
			alias := filepath.Join(home, "repos", "wtalias")
			if err := os.Symlink(wt, alias); err != nil {
				t.Fatal(err)
			}
			back := filepath.Join(gitRun, "worktrees", "app@wt", "gitdir")
			var removed error
			restore := gitx.SetDeleteStepHook(func(step, dir string) {
				if step == "pre-gate" {
					removed = os.Remove(back)
				}
			})
			defer restore()
			code := httpStatus(t, srv, "DELETE", "/repos/wtalias?force=true", nil)
			if removed != nil {
				t.Fatalf("the back-reference was not removed: %v", removed)
			}
			if code != http.StatusServiceUnavailable {
				t.Fatalf("delete of a link to a deregistered worktree = %d, want 503", code)
			}
			if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
				t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
			}
			if _, err := os.Lstat(alias); err != nil {
				t.Fatalf("the link is gone: %v", err)
			}
		})
	}
}

// A `git worktree lock`ed worktree of such a repository refuses a delete that asks to stop its
// session before anything is stopped: the lock is read from the common git directory. Unlocked,
// the same request stops the session and deletes the worktree, so the refusal is the lock's and
// not a lock state that could not be read.
func TestDeleteOfALockedWorktreeWithoutAWorkingCopyStopsNothing(t *testing.T) {
	for _, tc := range withoutWorkingCopyLayouts {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			gitRun, wt := tc.layout(t, home)
			session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})
			running := tmuxRunning(t, "aibare01")
			gitAt(t, gitRun, "worktree", "lock", "--reason", "keep", wt)

			url := "/repos/app@wt?force=true&stop=aibare01"
			if got := errCodeOf(t, srv, "DELETE", url, http.StatusConflict); got != "worktree_remove_failed" {
				t.Fatalf("delete of a locked worktree = %q, want worktree_remove_failed", got)
			}
			if !running("aibare01") {
				t.Fatal("the refused delete stopped the session")
			}
			if m, ok := session.ReadMeta("aibare01"); !ok || m.Archived {
				t.Fatalf("the refused delete shelved the session: meta=%+v ok=%v", m, ok)
			}
			if !gitx.IsGitRepo(wt) || len(worktreeArchives(t, srv)) != 0 {
				t.Fatal("the refused delete changed the worktree or the trash")
			}

			gitAt(t, gitRun, "worktree", "unlock", wt)
			do(t, srv, "DELETE", url, nil, http.StatusOK, nil)
			if running("aibare01") {
				t.Fatal("the session named in stop still runs")
			}
			if _, err := os.Stat(wt); err == nil {
				t.Fatal("the unlocked worktree folder is still there")
			}
		})
	}
}

// A copy whose commondir names a repository that does not register it is no linked worktree (git
// itself lists only the other repository's own folder), so it is deleted as the plain copy it
// always was instead of being refused.
func TestDeleteOfACopyWithAnUnregisteredCommondirGoesOnAsBefore(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	source := filepath.Join(home, "source")
	gitInit(t, source)
	app := filepath.Join(home, "repos", "app")
	private := filepath.Join(home, "private.git")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	gitAt(t, app, "init", "-q", "-b", "main", "--separate-git-dir", private)
	if err := os.WriteFile(filepath.Join(private, "commondir"), []byte(filepath.Join(source, ".git")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	do(t, srv, "DELETE", "/repos/app", nil, http.StatusOK, nil)
	if _, err := os.Stat(app); err == nil {
		t.Fatal("the copy is still there")
	}
}

// An ordinary linked worktree whose git cannot be asked for a moment is neither deleted as a plain
// folder nor refused with advice that fits only a repository without a working copy: it answers
// 503 and is left whole.
func TestDeleteOfAWorktreeWhenGitStopsAnsweringAsksToRetry(t *testing.T) {
	e := tombstoneSetup(t)
	tmuxSays(t, tmuxNoServer)
	path := os.Getenv("PATH")
	empty := t.TempDir()
	restore := gitx.SetDeleteStepHook(func(step, dir string) {
		if step == "pre-gate" {
			_ = os.Setenv("PATH", empty)
		}
	})
	defer restore()
	code := httpStatus(t, e.srv, "DELETE", "/repos/"+filepath.Base(e.wt)+"?force=true", nil)
	_ = os.Setenv("PATH", path)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("delete with git gone = %d, want 503", code)
	}
	if got, _ := os.ReadFile(filepath.Join(e.wt, "f")); string(got) != "edited" {
		t.Fatalf("the uncommitted edit is gone: %q", got)
	}
}

// A copy whose management directory sits under <common>/worktrees but that git does not register
// (no gitdir file pointing back at it) is no linked worktree: git lists only the common
// directory's own copy, so it is deleted as the plain copy it is, not refused with advice that
// fails. A gitdir file that points at another existing .git makes git list that other copy, and the
// delete is the has_worktrees refusal it always was, not the new one. The fixture is a real
// repository, and git is asked first, so a 200 is not git failing and counting zero.
func TestDeleteOfACopyInAHandMadeRegistryEntryGoesOnAsBefore(t *testing.T) {
	for _, tc := range []struct {
		backRef  string // "" = no gitdir file, else the folder whose .git it points at
		wantCode int
		wantErr  string
	}{
		{"", http.StatusOK, ""},
		{"elsewhere", http.StatusConflict, "has_worktrees"},
	} {
		t.Run("gitdir="+tc.backRef, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			common := filepath.Join(home, "common.git")
			commonWC := filepath.Join(home, "common-wc")
			if err := os.MkdirAll(commonWC, 0o755); err != nil {
				t.Fatal(err)
			}
			gitAt(t, commonWC, "init", "-q", "-b", "main", "--separate-git-dir", common)
			gitAt(t, commonWC, "commit", "-q", "--allow-empty", "-m", "init")
			app := filepath.Join(home, "repos", "app")
			entry := filepath.Join(common, "worktrees", "manual")
			if err := os.MkdirAll(app, 0o755); err != nil || os.MkdirAll(filepath.Dir(entry), 0o755) != nil {
				t.Fatal("mkdir")
			}
			gitAt(t, app, "init", "-q", "-b", "main", "--separate-git-dir", entry)
			if err := os.WriteFile(filepath.Join(entry, "commondir"), []byte("../..\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.backRef != "" {
				other := filepath.Join(home, tc.backRef, ".git")
				gitAt(t, home, "init", "-q", "-b", "main", tc.backRef)
				if err := os.WriteFile(filepath.Join(entry, "gitdir"), []byte(other+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			gitAt(t, app, "rev-parse", "--git-dir") // git reads the copy, and the next lists a repository
			gitAt(t, app, "worktree", "list", "--porcelain")

			var body struct {
				Error struct{ Code, Message string }
			}
			do(t, srv, "DELETE", "/repos/app", nil, tc.wantCode, &body)
			if body.Error.Code != tc.wantErr {
				t.Fatalf("answered %+v, want code %q", body.Error, tc.wantErr)
			}
			_, err := os.Stat(app)
			if (err == nil) != (tc.wantCode != http.StatusOK) {
				t.Fatalf("copy present = %v after a %d", err == nil, tc.wantCode)
			}
		})
	}
}

// A registered worktree whose back-reference cannot be read is one git still knows: the delete
// asks to retry and removes nothing, instead of deleting it (uncommitted work and all) as a plain
// copy.
func TestDeleteOfAWorktreeWithAnUnreadableBackReferenceIsLeftWhole(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	bare := filepath.Join(home, "store", "app.git")
	gitAt(t, home, "clone", "-q", "--bare", seed, bare)
	wt := filepath.Join(home, "repos", "app@wt")
	gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(bare, "worktrees", "app@wt", "gitdir")
	if err := os.Chmod(back, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(back, 0o644) })
	if f, err := os.Open(back); err == nil {
		_ = f.Close()
		t.Skip("file permissions are not enforced here (running as root)")
	}
	for _, q := range []string{"", "?force=true"} {
		if code := httpStatus(t, srv, "DELETE", "/repos/app@wt"+q, nil); code != http.StatusServiceUnavailable {
			t.Fatalf("delete%s = %d, want 503", q, code)
		}
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
	}
}

// The registry may be a link (worktrees -> records): the worktree is still registered, and deleted
// as one of a repository without a working copy, its trash entry pinned in the common git
// directory.
func TestDeleteAWorktreeWhoseRegistryIsALink(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	bare := filepath.Join(home, "store", "app.git")
	gitAt(t, home, "clone", "-q", "--bare", seed, bare)
	wt := filepath.Join(home, "repos", "app@wt")
	gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
	if err := os.Rename(filepath.Join(bare, "worktrees"), filepath.Join(bare, "records")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("records", filepath.Join(bare, "worktrees")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	deleteForeignWorktree(t, srv, bare, wt)
}

// The archive's recreate takes the bare repository from the trash entry only while it is still that
// repository: one put at the same path since, or none, gives no parent, rather than offering a new
// worktree of an unrelated repository.
func TestRecreateFromATrashEntryRefusesAnotherRepositoryAtItsPath(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	gitRun, wt := withoutWorkingCopyLayouts[0].layout(t, home)
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	deleteForeignWorktree(t, srv, gitRun, wt)
	if err := os.RemoveAll(gitRun); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Error struct{ Code string }
	}
	do(t, srv, "GET", "/repos/app@wt/recreate", nil, http.StatusNotFound, &body)
	if body.Error.Code != errCodeRecreateParentMissing {
		t.Fatalf("with the repository gone: %+v", body.Error)
	}
	other := filepath.Join(home, "other")
	gitAt(t, home, "init", "-q", "-b", "temp/wt", other)
	gitAt(t, other, "commit", "-q", "--allow-empty", "-m", "another history")
	gitAt(t, home, "clone", "-q", "--bare", other, gitRun)
	do(t, srv, "GET", "/repos/app@wt/recreate", nil, http.StatusNotFound, &body)
	if body.Error.Code != errCodeRecreateParentMissing {
		t.Fatalf("with another repository at its path: %+v", body.Error)
	}
}
