package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/kiro"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestDeleteWaitsForManagedChildAndCanRetry(t *testing.T) {
	e := tombstoneSetup(t)
	tmuxRunning(t)
	bin := filepath.Join(e.home, "kiro-cli")
	if err := os.WriteFile(bin, []byte(`#!/bin/sh
case "$1" in acp) ;; *) exit 0;; esac
read -r request
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{}}'
read -r request
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"test-delete"}}'
while read -r request; do :; done
while [ ! -f "$HOME/release-kiro" ]; do sleep .02; done
printf 'saved at exit\n' > managed-late.txt
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_KIRO_BIN", bin)
	m := session.Meta{Name: "aiaaaa1", Dir: e.wt, Kind: session.KindKiro, Driver: session.DriverManaged, Branch: "wt-x"}
	session.WriteMeta(m)
	if _, err := kiro.NewDriver().Resume(m); err != nil {
		t.Fatal(err)
	}
	releaseChild := func() error {
		return os.WriteFile(filepath.Join(e.home, "release-kiro"), nil, 0o644)
	}
	t.Cleanup(func() {
		kiro.DropHandle(m.Name)
		_ = releaseChild()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := agents.WaitManagedChildren(ctx, m.Name); err != nil {
			t.Errorf("cleaning up the test child: %v", err)
		}
	})
	const path = "/repos/app@wt-x?force=true&stop=aiaaaa1"
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Make the first request's exit wait expire while the child can still write.
	rec := httptest.NewRecorder()
	restoreHook := gitx.SetDeleteStepHook(func(step, dir string) {
		if dir == e.wt && step == "tombstone" {
			t.Error("started the snapshot before confirming the child exited")
		}
	})
	defer restoreHook()
	trashMux().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodDelete, path, nil))
	restoreHook()
	var res struct{ Error struct{ Code string } }
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || rec.Code != http.StatusInternalServerError || res.Error.Code != errCodeSessionsStopFailed {
		t.Fatalf("delete before child exit = %d %s", rec.Code, rec.Body)
	}
	if kiro.ManagedAlive(m.Name) || !agents.ManagedChildRunning(m.Name) {
		t.Fatal("the handle should be detached while its child is still running")
	}
	if stopped, _ := session.ReadMeta(m.Name); stopped.StoppedAt == "" || stopped.Archived {
		t.Fatalf("refused delete should keep the stopped session row: %+v", stopped)
	}
	if !gitx.IsLinkedWorktree(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
		t.Fatal("the refused delete changed the worktree or trash")
	}
	if got := errCodeOf(t, e.srv, http.MethodDelete, "/repos/app@wt-x?force=true", http.StatusConflict); got != errCodeSessionsRunningDelete {
		t.Fatalf("delete retry without stop = %q", got)
	}

	// The retry sees only the detached child. The file must already exist
	// when it reaches the tombstone, and must come back after restore.
	restoreHook = gitx.SetDeleteStepHook(func(step, dir string) {
		if dir != e.wt {
			return
		}
		switch step {
		case "halt":
			if err := releaseChild(); err != nil {
				t.Error(err)
			}
		case "tombstone":
			if agents.ManagedChildRunning(m.Name) {
				t.Error("started the snapshot before the Managed child exited")
			}
		}
	})
	defer restoreHook()
	do(t, e.srv, http.MethodDelete, path, nil, http.StatusOK, nil)
	arcs := worktreeArchives(t, e.srv)
	if len(arcs) != 1 {
		t.Fatalf("archives = %+v", arcs)
	}
	do(t, e.srv, http.MethodPost, "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if got, err := os.ReadFile(filepath.Join(e.wt, "managed-late.txt")); err != nil || string(got) != "saved at exit\n" {
		t.Fatalf("restored child output = %q, %v", got, err)
	}
}

func TestDeleteRefusesNestedRepoCreatedWhileStopping(t *testing.T) {
	e := tombstoneSetup(t)
	nested := filepath.Join(e.wt, "new-repo")
	running := tmuxRunningWith(t, tmuxFake{onKill: "git clone -q '" + e.parent + "' '" + nested + "'"}, "aiaaaa1")
	if got := errCodeOf(t, e.srv, http.MethodDelete, "/repos/app@wt-x?force=true&stop=aiaaaa1", http.StatusConflict); got != errCodeWorktreeNestedRepo {
		t.Fatalf("delete after nested repo appeared = %q", got)
	}
	if m, _ := session.ReadMeta("aiaaaa1"); running(m.Name) || m.Archived {
		t.Fatal("the refused delete should leave the session stopped and listed")
	}
	if !gitx.IsGitRepo(nested) || !gitx.IsLinkedWorktree(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
		t.Fatal("the refused delete changed the worktree or trash")
	}
}

// tmuxRunning puts a "tmux" first on PATH that reports the named sessions as running until a
// kill-session ends one, and returns whether a session still runs, so a test can watch a delete's
// ?stop= take effect or not.
func tmuxRunning(t *testing.T, names ...string) (running func(name string) bool) {
	t.Helper()
	return tmuxRunningWith(t, tmuxFake{}, names...)
}

// tmuxFake shapes tmuxRunningWith's tmux: onKill is shell run on a kill-session before the
// session ends (what the process wrote on its way out), and failHas / failKill make has-session /
// kill-session fail.
type tmuxFake struct {
	onKill            string
	failHas, failKill bool
	// state is the file listing the running tmux names; empty means one of its own.
	state string
}

func tmuxRunningWith(t *testing.T, f tmuxFake, names ...string) (running func(name string) bool) {
	t.Helper()
	state := f.state
	if state == "" {
		state = filepath.Join(t.TempDir(), "live")
	}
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
has-session) `+map[bool]string{true: "exit 1", false: `grep -qx "${3#=}" "$state"; exit $?`}[f.failHas]+`;;
kill-session) `+map[bool]string{true: "echo 'kill failed' >&2; exit 1", false: f.onKill + `
  grep -vx "${3#=}" "$state" > "$state.n"; mv "$state.n" "$state"; exit 0`}[f.failKill]+`;;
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

// The worktree's status and snapshot are read after the named session is stopped: what it wrote
// on its way out comes back with a restore (force), and makes a worktree that was clean refuse
// without force, with the session left stopped and listed.
func TestDeleteStopsTheSessionsBeforeReadingTheWorktree(t *testing.T) {
	e := tombstoneSetup(t)
	late := filepath.Join(e.wt, "late.txt")
	tmuxRunningWith(t, tmuxFake{onKill: "echo late > '" + late + "'"}, "aiaaaa1")
	do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=aiaaaa1", nil, http.StatusOK, nil)
	arcs := worktreeArchives(t, e.srv)
	if len(arcs) != 1 {
		t.Fatalf("archives = %+v", arcs)
	}
	do(t, e.srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if got, _ := os.ReadFile(late); string(got) != "late\n" {
		t.Fatalf("what the session wrote while it stopped = %q, want it back with the worktree", got)
	}

	e = tombstoneSetup(t)
	cleanWorktree(t, e)
	late = filepath.Join(e.wt, "late.txt")
	running := tmuxRunningWith(t, tmuxFake{onKill: "echo late > '" + late + "'"}, "aiaaaa1")
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?stop=aiaaaa1", http.StatusConflict); got != errCodeWorktreeDirty {
		t.Fatalf("worktree dirtied by the stopping session = %q", got)
	}
	if running("aiaaaa1") {
		t.Fatal("the session was not stopped")
	}
	if m, _ := session.ReadMeta("aiaaaa1"); m.Archived {
		t.Fatal("a refused delete shelved the stopped session")
	}
	if got, _ := os.ReadFile(late); string(got) != "late\n" || len(worktreeArchives(t, e.srv)) != 0 {
		t.Fatal("the refused delete changed the worktree or the trash")
	}
}

// A stop that did not take (tmux not answering whether the pane is there, or refusing to kill it)
// stops the delete with the copy left as it is: the session is not passed over as stopped.
func TestDeleteRefusesWhenTheNamedSessionDoesNotStop(t *testing.T) {
	for _, f := range []tmuxFake{{failHas: true}, {failKill: true}} {
		e := tombstoneSetup(t)
		running := tmuxRunningWith(t, f, "aiaaaa1")
		if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=aiaaaa1", http.StatusInternalServerError); got != errCodeSessionsStopFailed {
			t.Fatalf("%+v: = %q", f, got)
		}
		if !running("aiaaaa1") || !gitx.IsGitRepo(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
			t.Fatalf("%+v: the delete went on past a session that still runs", f)
		}
		if m, _ := session.ReadMeta("aiaaaa1"); m.Archived {
			t.Fatalf("%+v: the running session was shelved", f)
		}
	}
}

// Deleting a link to a clone removes the link alone, so it stops no session using the clone by its
// own path, named or not: that session refuses the delete as one the client did not list.
func TestDeletingALinkStopsNoSessionOfItsTarget(t *testing.T) {
	e := spaceDeleteSetup(t)
	repos := filepath.Join(e.home, "repos")
	real := filepath.Join(repos, "real")
	gitInit(t, real)
	if err := os.Symlink(real, filepath.Join(repos, "alias")); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aireal1", Dir: real, Kind: session.KindClaude})
	running := tmuxRunning(t, "aireal1")
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/alias?stop=aireal1", http.StatusConflict); got != errCodeSessionsRunningUnlisted {
		t.Fatalf("deleting the link = %q", got)
	}
	if !running("aireal1") {
		t.Fatal("deleting the link stopped a session of its target")
	}
	if _, err := os.Lstat(filepath.Join(repos, "alias")); err != nil {
		t.Fatalf("the link was removed: %v", err)
	}
}

// git's own worktree lock refuses the removal, so a delete asked to stop sessions answers it before
// stopping any.
func TestDeleteOfAGitLockedWorktreeStopsNothing(t *testing.T) {
	e := tombstoneSetup(t)
	gitAt(t, e.parent, "worktree", "lock", e.wt)
	running := tmuxRunning(t, "aiaaaa1")
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=aiaaaa1", http.StatusConflict); got != errCodeWorktreeRemoveFailed {
		t.Fatalf("git-locked worktree = %q", got)
	}
	if !running("aiaaaa1") || !gitx.IsGitRepo(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
		t.Fatal("the refused delete stopped the session or changed the worktree")
	}
}

// cleanWorktree drops the uncommitted work tombstoneSetup leaves in the worktree.
func cleanWorktree(t *testing.T, e tombstoneEnv) {
	t.Helper()
	gitAt(t, e.wt, "checkout", "--", "f")
	if err := os.Remove(filepath.Join(e.wt, "untracked.txt")); err != nil {
		t.Fatal(err)
	}
}

// The status read after the stop is the one that sees what the stopped sessions wrote, so one that
// cannot be read refuses the delete instead of passing for clean.
func TestDeleteRefusesAStatusItCannotReadAfterTheStop(t *testing.T) {
	e := tombstoneSetup(t)
	cleanWorktree(t, e)
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	flag := filepath.Join(t.TempDir(), "stopped")
	late := filepath.Join(e.wt, "late.txt")
	running := tmuxRunningWith(t, tmuxFake{onKill: "echo late > '" + late + "'; touch '" + flag + "'"}, "aiaaaa1")
	bin := t.TempDir()
	script := "#!/bin/sh\nif [ -e '" + flag + "' ]; then for a in \"$@\"; do [ \"$a\" = --porcelain=v2 ] && { echo 'fatal: cannot read' >&2; exit 128; }; done; fi\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?stop=aiaaaa1", http.StatusServiceUnavailable); got != "delete_failed" {
		t.Fatalf("status unreadable after the stop = %q", got)
	}
	if running("aiaaaa1") {
		t.Fatal("the session was not stopped")
	}
	if m, _ := session.ReadMeta("aiaaaa1"); m.Archived {
		t.Fatal("a refused delete shelved the stopped session")
	}
	if got, _ := os.ReadFile(late); string(got) != "late\n" || len(worktreeArchives(t, e.srv)) != 0 {
		t.Fatal("the refused delete changed the worktree or the trash")
	}
}

// The guards are asked again on the read the stop works from: a locked session, or a running one
// nobody named, that came to live in the copy since the decision refuses the delete before
// anything is stopped.
func TestDeleteAsksTheGuardsAgainBeforeTheStop(t *testing.T) {
	for _, c := range []struct {
		name string
		meta session.Meta
		runs bool
		stop string
		code string
		want int
	}{
		// Named too: a lock is refused whatever the request names.
		{"locked", session.Meta{Name: "ailate1", Kind: session.KindClaude, Locked: true}, true, "aiaaaa1,ailate1", errCodeLockedSessions, http.StatusForbidden},
		{"running", session.Meta{Name: "ailate2", Kind: session.KindClaude}, true, "aiaaaa1", errCodeSessionsRunningUnlisted, http.StatusConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := tombstoneSetup(t)
			state := filepath.Join(t.TempDir(), "live")
			running := tmuxRunningWith(t, tmuxFake{state: state}, "aiaaaa1")
			restore := gitx.SetDeleteStepHook(func(step, dir string) {
				if step != "halt" {
					return
				}
				m := c.meta
				m.Dir = e.wt
				session.WriteMeta(m)
				if c.runs {
					f, err := os.OpenFile(state, os.O_APPEND|os.O_WRONLY, 0o644)
					if err != nil {
						t.Error(err)
						return
					}
					_, _ = f.WriteString(session.TmuxName(m.Name) + "\n")
					_ = f.Close()
				}
			})
			defer restore()
			if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop="+c.stop, c.want); got != c.code {
				t.Fatalf("= %q", got)
			}
			if !running("aiaaaa1") || !gitx.IsGitRepo(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
				t.Fatal("the refused delete stopped the session or changed the worktree")
			}
		})
	}
}
