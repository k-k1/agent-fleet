package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

type listedSessions struct{ Sessions []gitx.DeleteSession }

// flags is each listed session as "settles running locked", by name.
func (l listedSessions) flags() map[string]string {
	out := map[string]string{}
	for _, s := range l.Sessions {
		out[s.Name] = fmt.Sprintf("%t %t %t", s.Settles, s.Running, s.Locked)
	}
	return out
}

type refusedSessions struct {
	Error struct {
		Code     string
		Sessions []string
	}
}

// linkedShells writes two shells started through a link to e.wt, the second running.
func linkedShells(t *testing.T, e tombstoneEnv) (running func(string) bool) {
	t.Helper()
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(e.wt, link); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shlink1", Dir: link, Kind: session.KindShell})
	session.WriteMeta(session.Meta{Name: "shlink2", Dir: link, Kind: session.KindShell})
	return tmuxRunning(t, "shlink2")
}

// The list the confirm dialog shows is what the delete acts on: sessions reached through a link
// are in it, ones it only refuses on are marked as not settled, and others are not in it.
func TestDeleteSessionsListsWhatTheDeleteActsOn(t *testing.T) {
	e := tombstoneSetup(t)
	linkedShells(t, e)
	other := filepath.Join(e.home, "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aiarch1", Dir: e.wt, Kind: session.KindClaude, Archived: true})
	session.WriteMeta(session.Meta{Name: "aielse1", Dir: other, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "ailock1", Dir: e.wt, Kind: session.KindClaude, Locked: true})
	// Launched in the worktree through a link that now leads elsewhere: it refuses the delete while
	// it runs, and the delete can neither stop nor settle it.
	session.WriteMeta(session.Meta{Name: "aileft1", Dir: other, LaunchRoot: e.wt, Kind: session.KindClaude})
	tmuxRunning(t, "shlink2", "aileft1")

	var got listedSessions
	do(t, e.srv, "GET", "/repos/app@wt-x/delete-sessions", nil, http.StatusOK, &got)
	want := map[string]string{
		"aiaaaa1": "true false false",
		"aisub01": "true false false",
		"ailock1": "true false true",
		"shlink1": "true false false",
		"shlink2": "true true false",
		"aileft1": "false true false",
	}
	if f := got.flags(); fmt.Sprint(f) != fmt.Sprint(want) {
		t.Fatalf("listed = %v, want %v", f, want)
	}
}

// A link to a clone is removed as the link alone, so its list holds no session of the target.
func TestDeleteSessionsOfALinkLeavesOutItsTargetsSessions(t *testing.T) {
	e := spaceDeleteSetup(t)
	repos := filepath.Join(e.home, "repos")
	real := filepath.Join(repos, "real")
	gitInit(t, real)
	alias := filepath.Join(repos, "alias")
	if err := os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aireal1", Dir: real, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "ailink1", Dir: alias, Kind: session.KindClaude})
	tmuxSays(t, tmuxNoServer)
	mux := trashMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var got listedSessions
	do(t, srv, "GET", "/repos/alias/delete-sessions", nil, http.StatusOK, &got)
	if f := got.flags(); len(f) != 1 || f["ailink1"] == "" {
		t.Fatalf("listed = %v", f)
	}
}

// A delete that would settle a session ?expect= did not name refuses and names it, leaving
// everything as it was; naming it lets the delete through.
func TestDeleteSettlesNoSessionTheClientWasNotShown(t *testing.T) {
	e := tombstoneSetup(t)
	linkedShells(t, e)
	tmuxSays(t, tmuxNoServer)

	var res refusedSessions
	do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&expect=aiaaaa1,aisub01,shlink2", nil, http.StatusConflict, &res)
	if res.Error.Code != errCodeWorkingCopySessionsChanged || !slices.Equal(res.Error.Sessions, []string{"shlink1"}) {
		t.Fatalf("refusal = %+v", res.Error)
	}
	if _, ok := session.ReadMeta("shlink1"); !ok || !gitx.IsGitRepo(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
		t.Fatal("the refused delete changed the worktree, the sessions or the trash")
	}
	// Empty means the client showed none, not that it names no restriction.
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&expect=", http.StatusConflict); got != errCodeWorkingCopySessionsChanged {
		t.Fatalf("empty expect = %q", got)
	}

	// Said before the worktree's own refusals (it is dirty here), so nothing else is worked on first.
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt-x?expect=", http.StatusConflict); got != errCodeWorkingCopySessionsChanged {
		t.Fatalf("dirty worktree with an unlisted session = %q", got)
	}

	do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&expect=aiaaaa1,aisub01,shlink1,shlink2", nil, http.StatusOK, nil)
}

// The running refusal names the sessions, so the dialog can say which.
func TestDeleteRefusalNamesTheRunningSessions(t *testing.T) {
	e := tombstoneSetup(t)
	linkedShells(t, e)
	for q, code := range map[string]string{
		"?force=true":              errCodeSessionsRunningDelete,
		"?force=true&stop=aiaaaa1": errCodeSessionsRunningUnlisted,
	} {
		var res refusedSessions
		do(t, e.srv, "DELETE", "/repos/app@wt-x"+q, nil, http.StatusConflict, &res)
		if res.Error.Code != code || !slices.Equal(res.Error.Sessions, []string{"shlink2"}) {
			t.Fatalf("%s: refusal = %+v", q, res.Error)
		}
	}
}

// A session that comes to live in the copy while the delete runs is held to ?expect= too: before
// anything is stopped, and again on the read the delete settles by.
func TestDeleteHoldsLateSessionsToTheExpectList(t *testing.T) {
	for _, c := range []struct {
		step    string
		stopped bool // the named session was already stopped when the late one appeared
	}{{"halt", false}, {"tombstone", true}} {
		t.Run(c.step, func(t *testing.T) {
			e := tombstoneSetup(t)
			running := tmuxRunning(t, "aiaaaa1")
			restore := gitx.SetDeleteStepHook(func(step, dir string) {
				if step == c.step {
					session.WriteMeta(session.Meta{Name: "ailate1", Dir: e.wt, Kind: session.KindShell})
				}
			})
			defer restore()
			var res refusedSessions
			do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true&stop=aiaaaa1&expect=aiaaaa1,aisub01", nil, http.StatusConflict, &res)
			if res.Error.Code != errCodeWorkingCopySessionsChanged || !slices.Equal(res.Error.Sessions, []string{"ailate1"}) {
				t.Fatalf("refusal = %+v", res.Error)
			}
			if running("aiaaaa1") == c.stopped {
				t.Fatalf("aiaaaa1 running = %t", running("aiaaaa1"))
			}
			if _, ok := session.ReadMeta("ailate1"); !ok || !gitx.IsGitRepo(e.wt) || len(worktreeArchives(t, e.srv)) != 0 {
				t.Fatal("the refused delete changed the worktree, the sessions or the trash")
			}
		})
	}
}

// A session that turns up in the folder after the settling read was not shown to the client, so a
// delete with ?expect= leaves it; without ?expect= it is settled as before.
func TestDeleteWithExpectSettlesNothingThatTurnsUpLater(t *testing.T) {
	for _, c := range []struct {
		name, query string
		left        bool
	}{
		{"expect", "&expect=aiaaaa1,aisub01", true},
		{"no expect", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := tombstoneSetup(t)
			tmuxSays(t, tmuxNoServer)
			restore := gitx.SetDeleteStepHook(func(step, dir string) {
				if step == "trash-shell" {
					session.WriteMeta(session.Meta{Name: "shlate1", Dir: e.wt, Kind: session.KindShell})
				}
			})
			defer restore()
			do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true"+c.query, nil, http.StatusOK, nil)
			if _, ok := session.ReadMeta("shlate1"); ok != c.left {
				t.Fatalf("late session still there = %t, want %t", ok, c.left)
			}
		})
	}
}
