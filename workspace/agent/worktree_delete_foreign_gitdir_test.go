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
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return home, srv
}

// A linked worktree whose repository has no working copy of its own (a bare repository, a
// --separate-git-dir copy not called .git) is recognised as the repo list does, by its gitfile
// and commondir, and refused with a clear message: nothing here knows where its trash entry or its delete marks would live. Judged by the
// "/.git/worktrees/" substring it took the plain-copy branch instead, and the Agent answered
// has_worktrees or removed the folder behind git's back.
func TestDeleteRefusesAWorktreeOfARepositoryWithoutAWorkingCopy(t *testing.T) {
	for _, tc := range []struct {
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, srv := foreignGitDirEnv(t)
			gitRun, wt := tc.layout(t, home)
			session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{"", "?force=true"} {
				var body struct {
					Error struct{ Code, Message string }
				}
				do(t, srv, "DELETE", "/repos/"+filepath.Base(wt)+q, nil, http.StatusConflict, &body)
				if body.Error.Code != "delete_failed" || !strings.Contains(body.Error.Message, "without a working copy") {
					t.Fatalf("delete%s answered %+v, want the worktree refused as one without a working copy", q, body.Error)
				}
			}
			if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
				t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
			}
			if list := gitAt(t, gitRun, "worktree", "list", "--porcelain"); !strings.Contains(list, "app@wt") {
				t.Fatalf("the worktree was deregistered:\n%s", list)
			}
			if m, ok := session.ReadMeta("aibare01"); !ok || m.Archived {
				t.Fatalf("the session was settled by a refused delete: %+v %v", m, ok)
			}
		})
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

// A link to a worktree of such a repository is removed as the link alone, as before; the worktree
// it points at, its uncommitted file, its registration and its session stay. The direct delete of
// the same worktree is the refusal.
func TestDeleteOfALinkToAWorktreeWithoutAWorkingCopyRemovesOnlyTheLink(t *testing.T) {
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
	session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})
	alias := filepath.Join(home, "repos", "wtalias")
	if err := os.Symlink(wt, alias); err != nil {
		t.Fatal(err)
	}

	if code := httpStatus(t, srv, "DELETE", "/repos/app@wt", nil); code != http.StatusConflict {
		t.Fatalf("direct delete = %d, want 409", code)
	}
	do(t, srv, "DELETE", "/repos/wtalias", nil, http.StatusOK, nil)
	if _, err := os.Lstat(alias); err == nil {
		t.Fatal("the link is still there")
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the worktree's uncommitted file is gone: %q, %v", got, err)
	}
	if list := gitAt(t, bare, "worktree", "list", "--porcelain"); !strings.Contains(list, "app@wt") {
		t.Fatalf("the worktree was deregistered:\n%s", list)
	}
	if m, ok := session.ReadMeta("aibare01"); !ok || m.Archived {
		t.Fatalf("the worktree's session was settled: %+v %v", m, ok)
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

// The registry may be a link (worktrees -> records): the worktree is still registered, and still
// refused as one of a repository without a working copy.
func TestDeleteRefusesAWorktreeWhoseRegistryIsALink(t *testing.T) {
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
	var body struct {
		Error struct{ Code, Message string }
	}
	do(t, srv, "DELETE", "/repos/app@wt?force=true", nil, http.StatusConflict, &body)
	if !strings.Contains(body.Error.Message, "without a working copy") {
		t.Fatalf("answered %+v, want the refusal for a worktree without a working copy", body.Error)
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
	}
}
