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

// A worktree whose common git directory is not <main copy>/.git (a bare repository, a
// --separate-git-dir copy) is deleted as the linked worktree it is, with git run from the common
// directory. Judged by the "/.git/worktrees/" substring it went down the plain-copy branch and
// the Agent answered has_worktrees (the bare repository is not a worktree's parent) or removed
// the folder behind git's back.
func TestDeleteWorktreeOfBareOrSeparateGitDirRepository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	for _, tc := range []struct {
		name string
		// layout creates the repository and returns the directory to run git in and the worktree path.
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
		{"bare repository called .git", func(t *testing.T, home string) (string, string) {
			seed := filepath.Join(home, "seed")
			gitInit(t, seed)
			bare := filepath.Join(home, "store", "app", ".git")
			gitAt(t, home, "clone", "-q", "--bare", seed, bare)
			wt := filepath.Join(home, "repos", "app@wt")
			gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
			return bare, wt
		}},
		{"separate git dir", func(t *testing.T, home string) (string, string) {
			main := filepath.Join(home, "repos", "app")
			gitDir := filepath.Join(home, "gitdirs", "app.git")
			if err := os.MkdirAll(main, 0o755); err != nil || os.MkdirAll(filepath.Dir(gitDir), 0o755) != nil {
				t.Fatal(err)
			}
			gitAt(t, main, "init", "-q", "-b", "main", "--separate-git-dir", gitDir)
			gitAt(t, main, "commit", "-q", "--allow-empty", "-m", "init")
			wt := filepath.Join(home, "repos", "app@wt")
			gitAt(t, main, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
			return gitDir, wt
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
			t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
			srv := httptest.NewServer(trashMux())
			defer srv.Close()
			gitRun, wt := tc.layout(t, home)
			if !gitx.IsLinkedWorktree(wt) {
				t.Fatal("the fixture's worktree is not read as a linked worktree")
			}
			session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})

			// A dirty tree must be refused without force, like any linked worktree: the plain-copy
			// branch would have deleted it without asking.
			if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
				t.Fatal(err)
			}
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
			if list := gitAt(t, gitRun, "worktree", "list", "--porcelain"); strings.Contains(list, "app@wt") {
				t.Fatalf("the worktree is still registered:\n%s", list)
			}
			if refs := gitAt(t, gitRun, "for-each-ref", gitx.DeletedWorktreeRefPrefix); strings.TrimSpace(refs) == "" {
				t.Fatal("the delete left no pin in the common git directory (no trash entry)")
			}
			if m, ok := session.ReadMeta("aibare01"); !ok || !m.Archived {
				t.Fatalf("the stopped session was not shelved: meta=%+v ok=%v", m, ok)
			}
		})
	}
}
