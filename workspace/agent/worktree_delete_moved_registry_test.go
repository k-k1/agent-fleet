package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// moveRegistryBehindALink moves what the worktree's gitfile names into common/records and leaves
// a link where it was: the entry alone (worktrees/<id> -> ../records/<id>) or the whole registry
// (worktrees -> records). git follows either and keeps reading the worktree, and prints the
// records path as its git directory.
func moveRegistryBehindALink(t *testing.T, common, id string, whole bool) {
	t.Helper()
	reg, records := filepath.Join(common, "worktrees"), filepath.Join(common, "records")
	if whole {
		if err := os.Rename(reg, records); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("records", reg); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := os.MkdirAll(records, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(reg, id), filepath.Join(records, id)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "records", id), filepath.Join(reg, id)); err != nil {
		t.Fatal(err)
	}
}

// A worktree whose registry entry, or whole registry, was moved behind a link is a linked worktree
// git reads fine, though the git directory it prints misses the "/.git/worktrees/" rule. Under a
// working copy's .git it is deleted the way the same layout without the link is (dirty refused,
// force recorded in the trash, deregistered, restored); before, it answered 503 on every try (the
// whole registry) or was counted as a worktree hanging off itself (the entry alone).
func TestDeleteAndRestoreAWorktreeWhoseRegistryWasMovedBehindALink(t *testing.T) {
	for _, whole := range []bool{false, true} {
		name := "entry"
		if whole {
			name = "whole registry"
		}
		t.Run(name, func(t *testing.T) {
			e := tombstoneSetup(t)
			tmuxSays(t, tmuxNoServer)
			id := filepath.Base(e.wt)
			moveRegistryBehindALink(t, filepath.Join(e.parent, ".git"), id, whole)
			if gitx.IsLinkedWorktree(e.wt) {
				t.Fatal("the fixture's git directory still matches the substring rule")
			}
			gitAt(t, e.wt, "status", "--porcelain") // git still reads the worktree

			var body struct {
				Error struct{ Code, Message string }
			}
			do(t, e.srv, "DELETE", "/repos/"+id, nil, http.StatusConflict, &body)
			if body.Error.Code != "worktree_dirty" {
				t.Fatalf("delete of the dirty worktree answered %+v, want worktree_dirty", body.Error)
			}
			do(t, e.srv, "DELETE", "/repos/"+id+"?force=true", nil, http.StatusOK, nil)
			if _, err := os.Stat(e.wt); err == nil {
				t.Fatal("the worktree folder is still there")
			}
			if list := gitAt(t, e.parent, "worktree", "list", "--porcelain"); strings.Contains(list, id) {
				t.Fatalf("the worktree is still registered:\n%s", list)
			}
			arcs := worktreeArchives(t, e.srv)
			if len(arcs) != 1 || arcs[0].Worktree == nil {
				t.Fatalf("archives = %+v, want the worktree's trash entry", arcs)
			}
			do(t, e.srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
			if got, err := os.ReadFile(filepath.Join(e.wt, "f")); err != nil || string(got) != "edited" {
				t.Fatalf("the uncommitted edit did not come back: %q, %v", got, err)
			}
		})
	}
}

// A bare repository's worktree whose registry entry alone is a link (worktrees/<id> ->
// records/<id>) is still registered, and refused as one of a repository without a working copy,
// as it is with the whole registry a link. Before, the entry was not recognised and the delete fell
// through to the plain-copy branch.
func TestDeleteRefusesAWorktreeOfABareRepositoryWhoseEntryIsALink(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	seed := filepath.Join(home, "seed")
	gitInit(t, seed)
	bare := filepath.Join(home, "store", "app.git")
	gitAt(t, home, "clone", "-q", "--bare", seed, bare)
	wt := filepath.Join(home, "repos", "app@wt")
	gitAt(t, bare, "worktree", "add", "-q", "-b", "temp/wt", wt, "main")
	moveRegistryBehindALink(t, bare, "app@wt", false)
	if err := os.WriteFile(filepath.Join(wt, "wip.txt"), []byte("wip"), 0o644); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aibare01", Dir: wt, Kind: session.KindClaude})
	for _, q := range []string{"", "?force=true"} {
		var body struct {
			Error struct{ Code, Message string }
		}
		do(t, srv, "DELETE", "/repos/app@wt"+q, nil, http.StatusConflict, &body)
		if body.Error.Code != "delete_failed" || !strings.Contains(body.Error.Message, "without a working copy") {
			t.Fatalf("delete%s answered %+v, want the refusal for a worktree without a working copy", q, body.Error)
		}
	}
	assertWorktreeKept(t, bare, wt)
	if m, ok := session.ReadMeta("aibare01"); !ok || m.Archived {
		t.Fatalf("the session was settled by a refused delete: %+v %v", m, ok)
	}
}

// A worktree whose commondir is a named pipe held the delete's first git run (the linked-worktree
// check) forever, and the deletion gate with it, so every later delete and lock waited too. The
// run is bounded now: the delete answers 503 and leaves the worktree, and the gate is free.
func TestDeleteOfAWorktreeWithAPipeForCommondirIsBounded(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app, wt := gitFailureWorktree(t, home)
	commondir := filepath.Join(app, ".git", "worktrees", "app@wt", "commondir")
	if err := os.Remove(commondir); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(commondir, 0o644); err != nil {
		t.Skip("mkfifo:", err)
	}
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		// No t.Fatal off the test goroutine: the outcome goes back on the channel.
		req, err := http.NewRequest("DELETE", srv.URL+"/repos/app@wt?force=true", nil)
		if err != nil {
			done <- result{err: err}
			return
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- result{err: err}
			return
		}
		_ = res.Body.Close()
		done <- result{code: res.StatusCode}
	}()
	select {
	case r := <-done:
		if r.err != nil || r.code != http.StatusServiceUnavailable {
			t.Fatalf("delete = %d, %v; want 503", r.code, r.err)
		}
	case <-time.After(20 * time.Second):
		// Unblock git's open of the pipe so the server can close. O_NONBLOCK: with no reader
		// waiting a plain open for writing would block the test itself.
		if f, err := os.OpenFile(commondir, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = f.Close()
		}
		t.Fatalf("the delete still waits after %v; the git run is not bounded", time.Since(start))
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
	}
	// The gate is free: a delete of another folder goes through.
	gitInit(t, filepath.Join(home, "repos", "other"))
	do(t, srv, "DELETE", "/repos/other", nil, http.StatusOK, nil)
}

// A registry entry that is a link to a copy's git directory registers nothing by itself: without a
// gitdir file pointing back at the copy git does not list it, so the copy is deleted as the plain
// copy it is; with one pointing at another existing .git, git lists that other copy, and the delete
// is the has_worktrees refusal. The link only widens which entries are looked at, never the
// back-reference check.
func TestDeleteOfACopyBehindALinkedRegistryEntryNeedsItsBackReference(t *testing.T) {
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
			entry := filepath.Join(common, "records", "manual")
			if err := os.MkdirAll(app, 0o755); err != nil || os.MkdirAll(filepath.Join(common, "worktrees"), 0o755) != nil ||
				os.MkdirAll(filepath.Dir(entry), 0o755) != nil {
				t.Fatal("mkdir")
			}
			gitAt(t, app, "init", "-q", "-b", "main", "--separate-git-dir", entry)
			if err := os.WriteFile(filepath.Join(entry, "commondir"), []byte("../..\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join("..", "records", "manual"), filepath.Join(common, "worktrees", "manual")); err != nil {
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

// A worktree behind a moved registry whose back-reference cannot be read is not taken for the
// linked worktree git answered for: git reads the worktree without that file, but whether the
// repository still registers it is unknown, so the delete asks to retry and removes nothing.
func TestDeleteOfAWorktreeBehindAMovedRegistryWithAnUnreadableBackReferenceIsLeftWhole(t *testing.T) {
	home, srv := foreignGitDirEnv(t)
	app, wt := gitFailureWorktree(t, home)
	moveRegistryBehindALink(t, filepath.Join(app, ".git"), "app@wt", true)
	back := filepath.Join(app, ".git", "records", "app@wt", "gitdir")
	if err := os.Chmod(back, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(back, 0o644) })
	if f, err := os.Open(back); err == nil {
		_ = f.Close()
		t.Skip("file permissions are not enforced here (running as root)")
	}
	gitAt(t, wt, "rev-parse", "--absolute-git-dir") // git answers without the back-reference
	for _, q := range []string{"", "?force=true"} {
		if code := httpStatus(t, srv, "DELETE", "/repos/app@wt"+q, nil); code != http.StatusServiceUnavailable {
			t.Fatalf("delete%s = %d, want 503", q, code)
		}
	}
	if got, err := os.ReadFile(filepath.Join(wt, "wip.txt")); err != nil || string(got) != "wip" {
		t.Fatalf("the uncommitted file is gone: %q, %v", got, err)
	}
}
