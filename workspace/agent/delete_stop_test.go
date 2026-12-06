package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// tmuxRunning puts a "tmux" first on PATH that reports the named sessions as running until a
// kill-session ends one, and returns whether a session still runs, so a test can watch a delete's
// ?stop= take effect or not.
func tmuxRunning(t *testing.T, names ...string) (running func(name string) bool) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "live")
	var lines string
	for _, n := range names {
		lines += session.TmuxName(n) + "\n"
	}
	if err := os.WriteFile(state, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	tmuxSays(t, `state='`+state+`'
case "$1" in
list-sessions) cat "$state"; exit 0;;
has-session) grep -qx "${3#=}" "$state"; exit $?;;
kill-session) grep -vx "${3#=}" "$state" > "$state.n"; mv "$state.n" "$state"; exit 0;;
esac
exit 0
`)
	return func(name string) bool {
		raw, err := os.ReadFile(state)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(string(raw), "\n") {
			if l == session.TmuxName(name) {
				return true
			}
		}
		return false
	}
}

// A worktree's delete asked to stop its running session stops it, shelves it with the copy and
// records it on the tombstone, so restoring the worktree brings it back; without the ask the
// running session refuses the delete as before. A name in stop for a session elsewhere stops
// nothing.
func TestDeleteWorktreeStopsTheSessionsItIsAskedTo(t *testing.T) {
	e := tombstoneSetup(t)
	other := filepath.Join(e.home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aielse1", Dir: other, Kind: session.KindClaude})
	running := tmuxRunning(t, "aiaaaa1", "aielse1")

	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true", http.StatusConflict); got != errCodeSessionsRunningDelete {
		t.Fatalf("running session without stop = %q", got)
	}
	if !running("aiaaaa1") {
		t.Fatal("a delete without stop stopped the session")
	}

	do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=aiaaaa1,aielse1", nil, http.StatusOK, nil)
	if running("aiaaaa1") {
		t.Fatal("the session named in stop still runs")
	}
	if !running("aielse1") {
		t.Fatal("a session outside the copy was stopped because its name was in stop")
	}
	if m, _ := session.ReadMeta("aiaaaa1"); !m.Archived {
		t.Fatal("the stopped session was not shelved with the copy")
	}
	arcs := worktreeArchives(t, e.srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil || !strings.Contains(strings.Join(arcs[0].Worktree.Shelved, ","), "aiaaaa1") {
		t.Fatalf("the stopped session is not on the tombstone: %+v", arcs)
	}
	do(t, e.srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if m, _ := session.ReadMeta("aiaaaa1"); m.Archived {
		t.Fatal("the session stopped by the delete stayed on the shelf after the worktree came back")
	}
}

// A delete that is refused stops nothing it was asked to stop: a lock in the copy, a worktree with
// work the client did not force, and a running session the client did not name each leave the
// named session running and on the list.
func TestRefusedDeleteLeavesTheSessionsItWouldStop(t *testing.T) {
	e := tombstoneSetup(t)
	running := tmuxRunning(t, "aiaaaa1")
	untouched := func(why string) {
		t.Helper()
		if !running("aiaaaa1") {
			t.Fatalf("%s: the session named in stop was stopped", why)
		}
		if m, _ := session.ReadMeta("aiaaaa1"); m.Archived {
			t.Fatalf("%s: the session named in stop was shelved", why)
		}
		if !gitx.IsGitRepo(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
			t.Fatalf("%s: the refused delete changed the worktree or the trash", why)
		}
	}

	session.WriteMeta(session.Meta{Name: "aisub01", Dir: filepath.Join(e.wt, "sub"), Kind: session.KindClaude, Branch: "wt-x", Locked: true})
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=aiaaaa1", http.StatusForbidden); got != errCodeLockedSessions {
		t.Fatalf("locked session = %q", got)
	}
	untouched("locked session")
	session.WriteMeta(session.Meta{Name: "aisub01", Dir: filepath.Join(e.wt, "sub"), Kind: session.KindClaude, Branch: "wt-x"})

	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?stop=aiaaaa1", http.StatusConflict); got != errCodeWorktreeDirty {
		t.Fatalf("dirty worktree without force = %q", got)
	}
	untouched("dirty worktree")

	running = tmuxRunning(t, "aiaaaa1", "aisub01")
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=aiaaaa1", http.StatusConflict); got != errCodeSessionsRunningUnlisted {
		t.Fatalf("running session not named = %q", got)
	}
	untouched("running session not named")

	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=../x", http.StatusBadRequest); got != "bad_name" {
		t.Fatalf("invalid name = %q", got)
	}
	untouched("invalid name")
}
