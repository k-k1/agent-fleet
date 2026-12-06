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
	done := make(chan int, 1)
	start := time.Now()
	go func() { done <- httpStatus(t, srv, "DELETE", "/repos/app@wt?force=true", nil) }()
	select {
	case code := <-done:
		if code != http.StatusServiceUnavailable {
			t.Fatalf("delete = %d, want 503", code)
		}
	case <-time.After(20 * time.Second):
		// Unblock git's open of the pipe so the server can close.
		if f, err := os.OpenFile(commondir, os.O_WRONLY, 0); err == nil {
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
