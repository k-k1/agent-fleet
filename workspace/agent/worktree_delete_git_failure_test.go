package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// gitFailureWorktree is ~/repos/app with a linked worktree app@wt holding an uncommitted file.
func gitFailureWorktree(t *testing.T, home string) (app, wt string) {
	t.Helper()
	app = filepath.Join(home, "repos", "app")
	gitInit(t, app)
	wt = filepath.Join(home, "repos", "app@wt")
	gitAt(t, app, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	return app, wt
}

func assertWorktreeKept(t *testing.T, app, wt string) {
	t.Helper()
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
	}
	if list := gitAt(t, app, "worktree", "list", "--porcelain"); !strings.Contains(list, "app@wt") {
		t.Fatalf("the worktree was deregistered:\n%s", list)
	}
}

// A worktree whose HEAD names a commit that is not there: git still finds the repository, but
// `git status` fails in it, and `rev-parse HEAD` fails like an unborn branch's would. Read as
// clean with no commit to pin, it was removed with `worktree remove --force` from the parent,
// uncommitted file and all, with no trash entry. The delete refuses instead, with force=true too.
func TestDeleteRefusesAWorktreeWhoseStatusCannotBeRead(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app, wt := gitFailureWorktree(t, home)
	head := filepath.Join(app, ".git", "worktrees", "app@wt", "HEAD")
	if err := os.WriteFile(head, []byte(strings.Repeat("1", 40)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", wt, "status").Run(); err == nil {
		t.Fatal("the fixture's git status succeeds; it must fail in the worktree")
	}
	if !gitx.IsLinkedWorktree(wt) {
		t.Fatal("the fixture's worktree is not read as a linked worktree")
	}
	session.WriteMeta(session.Meta{Name: "aifail01", Dir: wt, Kind: session.KindClaude})

	var body struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/app@wt", nil, http.StatusServiceUnavailable, &body)
	if body.Error.Code != "delete_failed" || !strings.Contains(body.Error.Message, "could not read the worktree's status") {
		t.Fatalf("delete answered %+v, want the status read refused", body.Error)
	}
	assertWorktreeKept(t, app, wt)

	// force skips the dirty check, but the trash entry still needs a commit or a confirmed
	// unborn branch: without either the worktree is not removed unrecorded.
	if code := httpStatus(t, srv, "DELETE", "/repos/app@wt?force=true", nil); code != http.StatusInternalServerError {
		t.Fatalf("forced delete = %d, want 500 (no trash entry could be written)", code)
	}
	assertWorktreeKept(t, app, wt)
	if m, ok := session.ReadMeta("aifail01"); !ok || m.Archived {
		t.Fatalf("the session was settled by a refused delete: %+v %v", m, ok)
	}
}

// The case the issue names: with extensions.worktreeConfig, a config.worktree broken after the
// delete classified the worktree fails every git run in it, while the parent's git, which removes
// it, still works. The status check refuses rather than read the failure as clean.
func TestDeleteRefusesWhenTheWorktreeConfigBreaksAfterTheGuards(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app, wt := gitFailureWorktree(t, home)
	gitAt(t, app, "config", "extensions.worktreeConfig", "true")
	cfg := filepath.Join(app, ".git", "worktrees", "app@wt", "config.worktree")
	var once sync.Once
	defer gitx.SetDeleteStepHook(func(step, dir string) {
		if step == "status" && dir == wt {
			once.Do(func() {
				if err := os.WriteFile(cfg, []byte("[core\n"), 0o644); err != nil {
					t.Error(err)
				}
			})
		}
	})()

	var body struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/app@wt", nil, http.StatusServiceUnavailable, &body)
	if !strings.Contains(body.Error.Message, "could not read the worktree's status") {
		t.Fatalf("delete answered %+v, want the status read refused", body.Error)
	}
	if err := exec.Command("git", "-C", wt, "status").Run(); err == nil {
		t.Fatal("the hook did not break the worktree's git")
	}
	assertWorktreeKept(t, app, wt)
}

// A worktree on an unborn branch has no commit to pin and is still deleted, unrecorded, as before.
func TestDeleteOfAnUnbornWorktreeStillGoesUnrecorded(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app := filepath.Join(home, "repos", "app")
	gitInit(t, app)
	wt := filepath.Join(home, "repos", "app@new")
	gitAt(t, app, "worktree", "add", "-q", "--orphan", "-b", "fresh", wt)
	do(t, srv, "DELETE", "/repos/app@new", nil, http.StatusOK, nil)
	if _, err := os.Stat(wt); err == nil {
		t.Fatal("the unborn worktree is still there")
	}
	if arcs := worktreeArchives(t, srv); len(arcs) != 0 {
		t.Fatalf("an unborn worktree left a trash entry: %+v", arcs)
	}
}

// A commondir file longer than the file rule reads (git reads it whole, dropping trailing line
// ends) still makes a linked worktree. For a bare repository the delete asks git, finds the
// worktree registered, and refuses it as one without a working copy, instead of taking it for a
// plain copy and counting the worktree itself as one hanging off it (has_worktrees).
func TestDeleteReadsAnOversizedCommondirAsGitDoes(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	bare := filepath.Join(home, "store", "app.git")
	gitAt(t, home, "clone", "-q", "--bare", seed, bare)
	wt := filepath.Join(home, "repos", "app@wt")
	gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
	commondir := filepath.Join(bare, "worktrees", "app@wt", "commondir")
	body, err := os.ReadFile(commondir)
	if err != nil {
		t.Fatal(err)
	}
	padded := strings.TrimRight(string(body), "\n") + strings.Repeat("\n", 4100)
	if err := os.WriteFile(commondir, []byte(padded), 0o644); err != nil {
		t.Fatal(err)
	}
	if list := gitAt(t, wt, "worktree", "list", "--porcelain"); !strings.Contains(list, "app@wt") {
		t.Fatalf("git no longer reads the padded commondir:\n%s", list)
	}
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/app@wt?force=true", nil, http.StatusConflict, &out)
	if out.Error.Code != "delete_failed" || !strings.Contains(out.Error.Message, "without a working copy") {
		t.Fatalf("delete answered %+v, want the worktree refused as one without a working copy", out.Error)
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
	}
}

// A half-written branch ref reads as "(initial)" in `git status`, like an unborn branch, while the
// branch holds commits: a forced delete would have removed the worktree with no trash entry. It
// is refused, and nothing is removed.
func TestForcedDeleteRefusesAWorktreeWithATornBranchRef(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app, wt := gitFailureWorktree(t, home)
	if err := os.WriteFile(filepath.Join(app, ".git", "refs", "heads", "temp", "wt"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/app@wt?force=true", nil, http.StatusInternalServerError, &body)
	if body.Error.Code != "worktree_archive_failed" {
		t.Fatalf("forced delete answered %+v, want worktree_archive_failed", body.Error)
	}
	assertWorktreeKept(t, app, wt)
}

// padCommondir makes git dir gd's commondir longer than the file rule reads, keeping what git
// reads from it (git drops the trailing line ends).
func padCommondir(t *testing.T, gd, target string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(gd, "commondir"), []byte(target+strings.Repeat("\n", 4100)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// git's answer is taken as it spells the path: a git directory whose name ends in a space is
// still the one git named. A plain copy whose padded commondir names its own git directory is
// deleted as before, and a worktree of a bare repository whose name ends in a space is refused.
func TestDeleteKeepsTrailingSpacesInGitsCommonDir(t *testing.T) {
	t.Run("plain copy", func(t *testing.T) {
		home, srv := foreignGitDirEnv(t)
		app := filepath.Join(home, "repos", "app")
		gd := filepath.Join(home, "gitdirs", "app.git ")
		if err := os.MkdirAll(app, 0o755); err != nil || os.MkdirAll(filepath.Dir(gd), 0o755) != nil {
			t.Fatal("mkdir")
		}
		gitAt(t, app, "init", "-q", "-b", "main", "--separate-git-dir", gd)
		gitAt(t, app, "commit", "-q", "--allow-empty", "-m", "init")
		padCommondir(t, gd, ".")
		gitAt(t, app, "status")
		do(t, srv, "DELETE", "/repos/app", nil, http.StatusOK, nil)
		if _, err := os.Stat(app); err == nil {
			t.Fatal("the copy is still there")
		}
	})
	t.Run("worktree of a bare repository", func(t *testing.T) {
		home, srv := foreignGitDirEnv(t)
		seed := filepath.Join(home, "seed")
		gitInit(t, seed)
		bare := filepath.Join(home, "store", "app.git ")
		gitAt(t, home, "clone", "-q", "--bare", seed, bare)
		wt := filepath.Join(home, "repos", "app@wt")
		gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
		gd := filepath.Join(bare, "worktrees", "app@wt")
		body, err := os.ReadFile(filepath.Join(gd, "commondir"))
		if err != nil {
			t.Fatal(err)
		}
		padCommondir(t, gd, strings.TrimRight(string(body), "\n"))
		var out struct {
			Error struct{ Code, Message string }
		}
		do(t, srv, "DELETE", "/repos/app@wt?force=true", nil, http.StatusConflict, &out)
		if !strings.Contains(out.Error.Message, "without a working copy") {
			t.Fatalf("delete answered %+v, want the worktree refused as one without a working copy", out.Error)
		}
		if _, err := os.Stat(wt); err != nil {
			t.Fatalf("the worktree is gone: %v", err)
		}
	})
}

// A padded commondir git cannot follow (it names a folder that is gone) gets no answer from git:
// the delete answers 503 and removes nothing. Taken for a plain copy, it was removed as a folder
// behind its repository's back.
func TestDeleteAnswers503WhenGitCannotReadAnOversizedCommondir(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app, wt := gitFailureWorktree(t, home)
	gd := filepath.Join(app, ".git", "worktrees", "app@wt")
	padCommondir(t, gd, filepath.Join(home, "gone"))
	var out struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/app@wt?force=true", nil, http.StatusServiceUnavailable, &out)
	if out.Error.Code != "delete_failed" {
		t.Fatalf("delete answered %+v, want 503 delete_failed", out.Error)
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
	}
}

// An unborn worktree whose index git cannot read: HEAD names an absent branch, but `git status`
// fails. A forced delete skips the dirty check, and without a readable status it is not taken for
// an unborn worktree with nothing to record: it is refused and nothing is removed.
func TestForcedDeleteRefusesAnUnbornWorktreeWithATornIndex(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app := filepath.Join(home, "repos", "app")
	gitInit(t, app)
	wt := filepath.Join(home, "repos", "app@wt")
	gitAt(t, app, "worktree", "add", "-q", "--orphan", "-b", "fresh", wt)
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, ".git", "worktrees", "app@wt", "index"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("git", "-C", wt, "status").Run(); err == nil {
		t.Fatal("the fixture's git status succeeds; it must fail in the worktree")
	}
	var body struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/app@wt?force=true", nil, http.StatusInternalServerError, &body)
	if body.Error.Code != "worktree_archive_failed" {
		t.Fatalf("forced delete answered %+v, want worktree_archive_failed", body.Error)
	}
	assertWorktreeKept(t, app, wt)
}

// A commondir that is a link to a regular file git reads is followed as git follows it: a plain
// copy whose link leads to a padded commondir naming its own git directory is deleted as before.
func TestDeleteFollowsACommondirLinkToARegularFile(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app := filepath.Join(home, "repos", "app")
	gd := filepath.Join(home, "gitdirs", "app.git")
	if err := os.MkdirAll(app, 0o755); err != nil || os.MkdirAll(filepath.Dir(gd), 0o755) != nil {
		t.Fatal("mkdir")
	}
	gitAt(t, app, "init", "-q", "-b", "main", "--separate-git-dir", gd)
	gitAt(t, app, "commit", "-q", "--allow-empty", "-m", "init")
	real := filepath.Join(home, "commondir.real")
	if err := os.WriteFile(real, []byte("."+strings.Repeat("\n", 4100)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(gd, "commondir")); err != nil {
		t.Fatal(err)
	}
	gitAt(t, app, "status")
	do(t, srv, "DELETE", "/repos/app", nil, http.StatusOK, nil)
	if _, err := os.Stat(app); err == nil {
		t.Fatal("the copy is still there")
	}
}
