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
// --separate-git-dir copy) is judged linked, as the repo list does, and refused with a clear
// message: nothing here knows where its trash entry or its delete marks would live. Judged by the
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
			if !gitx.IsLinkedWorktree(wt) {
				t.Fatal("the fixture's worktree is not read as a linked worktree")
			}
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
	if m, _ := session.ReadMeta("aibare01"); m.Archived {
		t.Fatal("the worktree's AI session is still on the shelf")
	}
}
