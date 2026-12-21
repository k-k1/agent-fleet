package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// tmuxSays puts a "tmux" first on PATH that runs script, so a test decides what the delete's
// read of the running sessions sees.
func tmuxSays(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("AF_TMUX_SOCKET", "")
}

const (
	tmuxNoServer = "echo 'no server running on /tmp/tmux-1/default' >&2\nexit 1\n"
	tmuxDenied   = "echo 'error connecting to /tmp/tmux-1/default (Permission denied)' >&2\nexit 1\n"
)

// A space's delete that cannot tell which sessions live in it (a meta it cannot read, a tmux it
// cannot ask) answers 503 and changes nothing, rather than read the failure as "nothing there".
func TestDeleteSpaceRefusesWhatItCannotObserve(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Watched")
	writeAt(t, filepath.Join(sp.Dir, "f.md"), "x")
	session.WriteMeta(session.Meta{Name: "aiobs01", Dir: sp.Dir, Kind: session.KindClaude})
	still := func(what string) {
		t.Helper()
		if b, _ := os.ReadFile(filepath.Join(sp.Dir, "f.md")); string(b) != "x" {
			t.Fatalf("%s: the space was changed", what)
		}
		if n := len(spaceArchives(t, e.srv)); n != 0 {
			t.Fatalf("%s: left %d trash entries", what, n)
		}
		if m, _ := session.ReadMeta("aiobs01"); m.Archived {
			t.Fatalf("%s: a session was shelved", what)
		}
	}

	tmuxSays(t, tmuxDenied)
	if got := errCodeOf(t, e.srv, "DELETE", "/spaces/"+sp.Folder, http.StatusServiceUnavailable); got != errCodeSpaceSessionsUnobservable {
		t.Errorf("tmux unreachable = %q", got)
	}
	still("tmux unreachable")

	tmuxSays(t, tmuxNoServer)
	if err := os.WriteFile(session.MetaPath("brokn01"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := errCodeOf(t, e.srv, "DELETE", "/spaces/"+sp.Folder, http.StatusServiceUnavailable); got != errCodeSpaceSessionsUnobservable {
		t.Errorf("unreadable meta = %q", got)
	}
	still("unreadable meta")

	// Once the record is readable again the delete goes through.
	if err := os.Remove(session.MetaPath("brokn01")); err != nil {
		t.Fatal(err)
	}
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder, nil, http.StatusOK, nil)
}

// A session lives in a space whichever way its path is spelt: started at home with its subdir in
// the space, or through a link to it. The guards refuse while it runs, and the delete settles it
// and records it in the entry when it is stopped — the same set at every step.
func TestDeleteSpaceSettlesEverySpellingOfItsSessions(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Spelt")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(sp.Dir, link); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Format(time.RFC3339)
	session.WriteMeta(session.Meta{Name: "aihome1", Dir: e.home, Subdir: "spaces/" + sp.Folder + "/sub", Kind: session.KindClaude, CreatedAt: now})
	session.WriteMeta(session.Meta{Name: "ailink1", Dir: link, Kind: session.KindClaude, CreatedAt: now})
	session.WriteMeta(session.Meta{Name: "shlink1", Dir: filepath.Join(link, "sub"), Kind: session.KindShell, CreatedAt: now})
	session.WriteMeta(session.Meta{Name: "aihome2", Dir: e.home, Kind: session.KindClaude, CreatedAt: now})

	// Running: each spelling blocks the delete on its own.
	for _, name := range []string{"aihome1", "ailink1"} {
		tmuxSays(t, "echo "+session.TmuxPrefix+name+"\n")
		var body struct {
			Error struct {
				Code     string
				Sessions []string
			}
		}
		do(t, e.srv, "DELETE", "/spaces/"+sp.Folder, nil, http.StatusConflict, &body)
		// The refusal names the running session by its session name, which the dialog matches
		// against its own list (a display name would match nothing).
		if body.Error.Code != errCodeSpaceSessionsRunning || strings.Join(body.Error.Sessions, ",") != name {
			t.Fatalf("%s running = %+v", name, body)
		}
	}
	// Locked: likewise.
	session.WriteMeta(session.Meta{Name: "aihome1", Dir: e.home, Subdir: "spaces/" + sp.Folder + "/sub", Kind: session.KindClaude, CreatedAt: now, Locked: true})
	tmuxSays(t, tmuxNoServer)
	if got := errCodeOf(t, e.srv, "DELETE", "/spaces/"+sp.Folder, http.StatusForbidden); got != errCodeSpaceLockedSessions {
		t.Fatalf("locked subdir session = %q", got)
	}
	session.WriteMeta(session.Meta{Name: "aihome1", Dir: e.home, Subdir: "spaces/" + sp.Folder + "/sub", Kind: session.KindClaude, CreatedAt: now})

	var out struct{ Archive string }
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder, nil, http.StatusOK, &out)
	arcs := spaceArchives(t, e.srv)
	if len(arcs) != 1 || arcs[0].Space == nil || strings.Join(arcs[0].Space.Shelved, ",") != "aihome1,ailink1" {
		t.Fatalf("trash entries = %+v", arcs)
	}
	for _, n := range []string{"aihome1", "ailink1"} {
		if m, ok := session.ReadMeta(n); !ok || !m.Archived {
			t.Fatalf("%s was not shelved: %+v %v", n, m, ok)
		}
	}
	if _, ok := session.ReadMeta("shlink1"); ok || !trashHolds(t, "shlink1") {
		t.Fatalf("the shell reached through the link: listed=%v in trash=%v, want it in the trash", ok, trashHolds(t, "shlink1"))
	}
	if m, ok := session.ReadMeta("aihome2"); !ok || m.Archived {
		t.Fatalf("a session at home outside the space was settled: %+v %v", m, ok)
	}
	// Restoring the space takes them off the shelf by the same rule.
	do(t, e.srv, "POST", "/cleanup/archives/"+out.Archive+"/restore", nil, http.StatusOK, nil)
	for _, n := range []string{"aihome1", "ailink1"} {
		if m, _ := session.ReadMeta(n); m.Archived {
			t.Fatalf("%s is still on the shelf after the space came back", n)
		}
	}
}

// A working copy's delete reads its sessions the same way: an unreadable meta or a tmux it cannot
// ask answers 503 and removes nothing.
func TestDeleteRepoRefusesWhatItCannotObserve(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e := spaceDeleteSetup(t)
	dir := filepath.Join(e.home, "repos", "app")
	gitInit(t, dir)
	session.WriteMeta(session.Meta{Name: "shrepo1", Dir: dir, Kind: session.KindShell})

	tmuxSays(t, tmuxDenied)
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app", http.StatusServiceUnavailable); got != errCodeSessionsUnobservable {
		t.Errorf("tmux unreachable = %q", got)
	}
	tmuxSays(t, tmuxNoServer)
	if err := os.WriteFile(session.MetaPath("brokn02"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app", http.StatusServiceUnavailable); got != errCodeSessionsUnobservable {
		t.Errorf("unreadable meta = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("the working copy was removed: %v", err)
	}
	if _, ok := session.ReadMeta("shrepo1"); !ok {
		t.Fatal("the shell was trashed by a refused delete")
	}
	if err := os.Remove(session.MetaPath("brokn02")); err != nil {
		t.Fatal(err)
	}
	do(t, e.srv, "DELETE", "/repos/app", nil, http.StatusOK, nil)
	if _, ok := session.ReadMeta("shrepo1"); ok || !trashHolds(t, "shrepo1") {
		t.Fatal("the shell did not go to the trash with the working copy")
	}
}

// After the move the stopped sessions are settled as their meta is now, and only while they still
// live in the folder: one whose link was re-pointed elsewhere meanwhile stays where it is.
func TestSettleAfterTheMoveLeavesASessionMovedElsewhere(t *testing.T) {
	e := spaceDeleteSetup(t)
	gone := filepath.Join(e.home, "gone")
	elsewhere := filepath.Join(e.home, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(gone, link); err != nil { // dangles, as once the folder is moved
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aistay1", Dir: link, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "aimove1", Dir: elsewhere, Kind: session.KindClaude})
	tmuxSays(t, tmuxNoServer)
	gitx.ShelveSessionsUnder(gone, []session.Meta{{Name: "aistay1"}, {Name: "aimove1"}}, false)
	if m, _ := session.ReadMeta("aistay1"); !m.Archived {
		t.Fatal("a session reaching the removed folder through a dangling link was not shelved")
	}
	if m, _ := session.ReadMeta("aimove1"); m.Archived {
		t.Fatal("a session that no longer lives in the folder was shelved")
	}
}

// tmuxCountdown answers list-sessions with no server for the first ok calls and fails the rest;
// every other tmux call says there is no server.
func tmuxCountdown(t *testing.T, ok int) {
	t.Helper()
	n := filepath.Join(t.TempDir(), "n")
	tmuxSays(t, `case "$1" in
list-sessions)
  c=$(cat '`+n+`' 2>/dev/null || echo 0); c=$((c+1)); echo $c > '`+n+`'
  if [ $c -le `+strconv.Itoa(ok)+` ]; then echo 'no server running on /tmp/x' >&2; exit 1; fi
  echo 'error connecting to /tmp/x (Permission denied)' >&2; exit 1;;
esac
echo 'no server running on /tmp/x' >&2
exit 1
`)
}

// A delete reads its sessions twice before it changes anything (the decision, and the set it
// settles once marked); a failure of the second read refuses as well, with nothing changed. A read
// after the move that fails still settles the sessions decided before it.
func TestDeleteSpaceObservesEveryReadBeforeTheMove(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Counted")
	writeAt(t, filepath.Join(sp.Dir, "f.md"), "x")
	session.WriteMeta(session.Meta{Name: "aicnt01", Dir: sp.Dir, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "shcnt01", Dir: sp.Dir, Kind: session.KindShell})

	tmuxCountdown(t, 1)
	if got := errCodeOf(t, e.srv, "DELETE", "/spaces/"+sp.Folder, http.StatusServiceUnavailable); got != errCodeSpaceSessionsUnobservable {
		t.Fatalf("second read failing = %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(sp.Dir, "f.md")); string(b) != "x" || len(spaceArchives(t, e.srv)) != 0 {
		t.Fatal("a refused delete changed the space")
	}
	if _, ok := session.ReadMeta("shcnt01"); !ok {
		t.Fatal("a refused delete trashed the shell")
	}

	tmuxCountdown(t, 2)
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder, nil, http.StatusOK, nil)
	if m, _ := session.ReadMeta("aicnt01"); !m.Archived {
		t.Fatal("the read after the move failed and the decided AI session was left listed")
	}
	if _, ok := session.ReadMeta("shcnt01"); ok {
		t.Fatal("the shell was not trashed")
	}
}

// The working copy's delete reads the same way.
func TestDeleteRepoObservesEveryReadBeforeTheRemoval(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e := spaceDeleteSetup(t)
	dir := filepath.Join(e.home, "repos", "app")
	gitInit(t, dir)
	session.WriteMeta(session.Meta{Name: "aicnt02", Dir: dir, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "shcnt02", Dir: dir, Kind: session.KindShell})

	tmuxCountdown(t, 1)
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app", http.StatusServiceUnavailable); got != errCodeSessionsUnobservable {
		t.Fatalf("second read failing = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("the working copy was removed: %v", err)
	}
	if _, ok := session.ReadMeta("shcnt02"); !ok {
		t.Fatal("a refused delete trashed the shell")
	}

	tmuxCountdown(t, 2)
	do(t, e.srv, "DELETE", "/repos/app", nil, http.StatusOK, nil)
	if m, _ := session.ReadMeta("aicnt02"); !m.Archived {
		t.Fatal("the read after the removal failed and the decided AI session was left listed")
	}
}

// A sessions directory that cannot be listed refuses the delete.
func TestDeleteSpaceRefusesAnUnlistableSessionsDirectory(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Unlisted")
	tmuxSays(t, tmuxNoServer)
	notDir := filepath.Join(e.home, "sessions-file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AF_SESSIONS_DIR", notDir)
	if got := errCodeOf(t, e.srv, "DELETE", "/spaces/"+sp.Folder, http.StatusServiceUnavailable); got != errCodeSpaceSessionsUnobservable {
		t.Fatalf("unlistable sessions = %q", got)
	}
	if _, ok := spacex.Lookup(sp.Folder); !ok {
		t.Fatal("the space was moved")
	}
}

// A session started through a link that preceded `..`, and re-pointed since, still runs in the
// folder its process entered: the guards count the lexical clean, so the delete is refused.
func TestDeleteRepoRefusesASessionStartedThroughALinkRepointedSince(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e := spaceDeleteSetup(t)
	repos := filepath.Join(e.home, "repos")
	dir := filepath.Join(repos, "app")
	gitInit(t, dir)
	peer := filepath.Join(e.home, "other", "peer")
	if err := os.MkdirAll(filepath.Join(e.home, "other", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(peer, 0o755); err != nil {
		t.Fatal(err)
	}
	// Started while jump pointed at repos/peer, so the process entered repos/app; re-pointed since.
	if err := os.Symlink(peer, filepath.Join(repos, "jump")); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shjump1", Dir: filepath.Join(repos, "jump") + "/../app", Kind: session.KindShell})
	tmuxSays(t, "case \"$1\" in list-sessions) echo "+session.TmuxPrefix+"shjump1; exit 0;; esac\necho 'no server running on /tmp/x' >&2\nexit 1\n")
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/app", http.StatusConflict); got != errCodeSessionsRunningDelete {
		t.Fatalf("running session through a re-pointed link = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		t.Fatalf("the working copy was removed: %v", err)
	}
}

// A client that sent the sessions it showed (expect) is held to them: one the Agent finds in the
// space and the client did not name is reported, and nothing is changed until it is named.
func TestDeleteSpaceRefusesSessionsTheClientDidNotShow(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Shown")
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(sp.Dir, link); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aishow1", Dir: sp.Dir, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "shhide1", Dir: link, Kind: session.KindShell})
	tmuxSays(t, tmuxNoServer)

	var body struct {
		Error struct {
			Code     string
			Sessions []string
		}
	}
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder+"?expect=aishow1", nil, http.StatusConflict, &body)
	if body.Error.Code != errCodeSpaceSessionsChanged || strings.Join(body.Error.Sessions, ",") != "shhide1" {
		t.Fatalf("answer = %+v", body)
	}
	if _, ok := session.ReadMeta("shhide1"); !ok || len(spaceArchives(t, e.srv)) != 0 {
		t.Fatal("a refused delete changed something")
	}
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder+"?expect=aishow1,shhide1", nil, http.StatusOK, nil)
	if _, ok := session.ReadMeta("shhide1"); ok {
		t.Fatal("the shown shell was not trashed")
	}
}

// A worktree's delete shelves a session started at home with its subdir in the worktree, and one
// reached through a link, records both in the tombstone, and its restore takes both off the shelf.
func TestDeletedWorktreeRestoresEverySpellingOfItsSessions(t *testing.T) {
	e := tombstoneSetup(t)
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(e.wt, link); err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(e.home, filepath.Join(e.wt, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "aihome3", Dir: e.home, Subdir: rel, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "ailink3", Dir: link, Kind: session.KindClaude})
	tmuxSays(t, tmuxNoServer)

	do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true", nil, http.StatusOK, nil)
	arcs := worktreeArchives(t, e.srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil {
		t.Fatalf("archives = %+v", arcs)
	}
	shelved := strings.Join(arcs[0].Worktree.Shelved, ",")
	for _, n := range []string{"aihome3", "ailink3"} {
		if !strings.Contains(shelved, n) {
			t.Fatalf("tombstone shelf list %q misses %s", shelved, n)
		}
		if m, _ := session.ReadMeta(n); !m.Archived {
			t.Fatalf("%s was not shelved", n)
		}
	}
	do(t, e.srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	for _, n := range []string{"aihome3", "ailink3", "aiaaaa1", "aisub01"} {
		if m, _ := session.ReadMeta(n); m.Archived {
			t.Fatalf("%s is still on the shelf after the worktree came back", n)
		}
	}
}

// The set a worktree's delete settles is read once its status is checked and its tombstone is
// prepared, as late as the shelf list allows: a session taken off the shelf before then is shelved
// and recorded, so the restore brings it back too.
func TestWorktreeDeleteReadsItsSessionsAfterTheStatus(t *testing.T) {
	e := tombstoneSetup(t)
	session.WriteMeta(session.Meta{Name: "aiback1", Dir: e.wt, Kind: session.KindClaude, Archived: true})
	tmuxSays(t, tmuxNoServer)
	restore := gitx.SetDeleteStepHook(func(step, dir string) {
		if step == "tombstone" {
			sessionx.UpdateSessionMeta("aiback1", func(m *session.Meta) bool { m.Archived = false; return true })
		}
	})
	defer restore()
	do(t, e.srv, "DELETE", "/repos/app@wt-x?force=true", nil, http.StatusOK, nil)
	arcs := worktreeArchives(t, e.srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil || !strings.Contains(strings.Join(arcs[0].Worktree.Shelved, ","), "aiback1") {
		t.Fatalf("the session taken off the shelf before the tombstone is not in it: %+v", arcs)
	}
	if m, _ := session.ReadMeta("aiback1"); !m.Archived {
		t.Fatal("the session was not shelved")
	}
}

// Deleting a working copy that is a link removes the link alone: the stopped sessions living in its
// target stay where they are.
func TestDeletingALinkToAWorkingCopyLeavesItsTargetsSessions(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e := spaceDeleteSetup(t)
	real := filepath.Join(e.home, "repos", "real")
	gitInit(t, real)
	if err := os.Symlink(real, filepath.Join(e.home, "repos", "alias")); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shreal1", Dir: real, Kind: session.KindShell})
	session.WriteMeta(session.Meta{Name: "aireal1", Dir: real, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "shalias", Dir: filepath.Join(e.home, "repos", "alias"), Kind: session.KindShell})
	tmuxSays(t, tmuxNoServer)
	code := httpStatus(t, e.srv, "DELETE", "/repos/alias", nil)
	if code != http.StatusOK {
		t.Fatalf("delete of the link = %d", code)
	}
	if _, err := os.Lstat(filepath.Join(e.home, "repos", "alias")); !os.IsNotExist(err) {
		t.Fatalf("the link is still there: %v", err)
	}
	if _, ok := session.ReadMeta("shalias"); ok {
		t.Fatal("the shell spelt through the link was left listed")
	}
	if _, err := os.Stat(filepath.Join(real, ".git")); err != nil {
		t.Fatalf("the link's target was removed (delete = %d): %v", code, err)
	}
	if _, ok := session.ReadMeta("shreal1"); !ok {
		t.Fatalf("the target's shell was trashed by the link's delete (%d)", code)
	}
	if m, _ := session.ReadMeta("aireal1"); m.Archived {
		t.Fatalf("the target's AI session was shelved by the link's delete (%d)", code)
	}
}

// A link re-pointed into the space after the delete decided is not a session anyone decided, or
// was shown: the delete leaves it as it is.
func TestDeleteSpaceLeavesALinkRepointedInAfterTheDecision(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Late")
	elsewhere := filepath.Join(e.home, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shlate1", Dir: link, Kind: session.KindShell})
	session.WriteMeta(session.Meta{Name: "ailate1", Dir: link, Kind: session.KindClaude})
	tmuxSays(t, tmuxNoServer)
	prev := spaceAfterManifest
	t.Cleanup(func() { spaceAfterManifest = prev })
	spaceAfterManifest = func(string) {
		_ = os.Remove(link)
		_ = os.Symlink(sp.Dir, link)
	}
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder+"?expect=", nil, http.StatusOK, nil)
	if _, ok := session.ReadMeta("shlate1"); !ok {
		t.Fatal("a shell re-pointed in after the decision was trashed")
	}
	if m, _ := session.ReadMeta("ailate1"); m.Archived {
		t.Fatal("an AI session re-pointed in after the decision was shelved")
	}
}

// A shell whose link is re-pointed out of the space while it is being archived is left as it is:
// the trash asks again, at the point of removal, whether it still lives there.
func TestDeleteSpaceLeavesAShellRepointedOutDuringItsTrash(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Moving")
	elsewhere := filepath.Join(e.home, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(sp.Dir, link); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shmove2", Dir: link, Kind: session.KindShell})
	tmuxSays(t, tmuxNoServer)
	prev := trashAfterArchive
	t.Cleanup(func() { trashAfterArchive = prev })
	trashAfterArchive = func(m session.Meta) {
		if m.Name == "shmove2" {
			_ = os.Remove(link)
			_ = os.Symlink(elsewhere, link)
		}
	}
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder+"?expect=shmove2", nil, http.StatusOK, nil)
	if _, ok := session.ReadMeta("shmove2"); !ok {
		t.Fatal("a shell re-pointed out of the space during its trash was removed")
	}
	if trashHolds(t, "shmove2") {
		t.Fatal("the aborted trash left its archive behind")
	}
}

// The trash asks whether the shell still lives in the space right before its meta goes, after the
// checks that wait for tmux: a link re-pointed out of the space while the last of them runs leaves
// the shell as it is.
func TestDeleteSpaceAsksMembershipRightBeforeTheShellGoes(t *testing.T) {
	e := spaceDeleteSetup(t)
	sp := newSpace(t, "Lastcheck")
	elsewhere := filepath.Join(e.home, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(sp.Dir, link); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shlast1", Dir: link, Kind: session.KindShell})
	// has-session runs twice in the trash: before the archive, and in the final check. The second
	// re-points the link before it answers "not running".
	n := filepath.Join(t.TempDir(), "n")
	tmuxSays(t, `case "$1" in
has-session)
  c=$(cat '`+n+`' 2>/dev/null || echo 0); c=$((c+1)); echo $c > '`+n+`'
  if [ $c -eq 2 ]; then rm -f '`+link+`'; ln -s '`+elsewhere+`' '`+link+`'; fi
  echo "can't find session: x" >&2; exit 1;;
esac
echo 'no server running on /tmp/x' >&2
exit 1
`)
	do(t, e.srv, "DELETE", "/spaces/"+sp.Folder+"?expect=shlast1", nil, http.StatusOK, nil)
	if b, _ := os.ReadFile(n); strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("has-session ran %q times, the test needs 2", b)
	}
	if _, ok := session.ReadMeta("shlast1"); !ok {
		t.Fatal("a shell re-pointed out of the space during the final check was removed")
	}
}

// A link to a linked worktree is handed to `git worktree remove`, which removes the worktree it
// points at: its sessions are settled by the worktree's own path and recorded in the tombstone.
func TestDeletingALinkToALinkedWorktreeSettlesItsSessions(t *testing.T) {
	e := tombstoneSetup(t)
	alias := filepath.Join(e.home, "repos", "wtalias")
	if err := os.Symlink(e.wt, alias); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shwtrl1", Dir: e.wt, Kind: session.KindShell})
	tmuxSays(t, tmuxNoServer)
	do(t, e.srv, "DELETE", "/repos/wtalias?force=true", nil, http.StatusOK, nil)
	if gitx.IsGitRepo(e.wt) {
		t.Fatal("the worktree is still there")
	}
	if _, ok := session.ReadMeta("shwtrl1"); ok {
		t.Fatal("the removed worktree's shell was left listed")
	}
	if m, _ := session.ReadMeta("aiaaaa1"); !m.Archived {
		t.Fatal("the removed worktree's AI session was left listed")
	}
	arcs := worktreeArchives(t, e.srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil || !strings.Contains(strings.Join(arcs[0].Worktree.Shelved, ","), "aiaaaa1") {
		t.Fatalf("tombstone = %+v, want the worktree's AI session on its shelf list", arcs)
	}
	if !gitx.IsReposEntryPath(arcs[0].Worktree.Path, filepath.Base(e.wt)) {
		t.Fatalf("tombstone path = %q, want the worktree's own entry %q", arcs[0].Worktree.Path, e.wt)
	}
	// The restore, with the link still in place, brings the worktree back where it was, and its
	// AI session off the shelf.
	do(t, e.srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if !gitx.IsGitRepo(e.wt) {
		t.Fatal("the worktree did not come back")
	}
	if m, _ := session.ReadMeta("aiaaaa1"); m.Archived {
		t.Fatal("the worktree's AI session is still on the shelf")
	}
}

// The link is resolved once, before anything else: re-pointed to another worktree of the same
// clone while the delete runs, it sends no step there. The worktree it pointed at goes; the other,
// and its shell, stay.
func TestDeletingALinkToAWorktreeIgnoresARepointMidway(t *testing.T) {
	e := tombstoneSetup(t)
	other, err := gitx.EnsureWorktree(e.parent, "main", "wt-y", "")
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(e.home, "repos", "wtalias")
	if err := os.Symlink(e.wt, alias); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shother", Dir: other, Kind: session.KindShell})
	tmuxSays(t, tmuxNoServer)
	restore := gitx.SetDeleteStepHook(func(step, dir string) {
		if step == "status" || step == "tombstone" || step == "git-remove" {
			_ = os.Remove(alias)
			_ = os.Symlink(other, alias)
		}
	})
	defer restore()
	do(t, e.srv, "DELETE", "/repos/wtalias?force=true", nil, http.StatusOK, nil)
	if gitx.IsGitRepo(e.wt) {
		t.Fatal("the worktree the link pointed at when the delete began is still there")
	}
	if !gitx.IsGitRepo(other) {
		t.Fatal("the worktree the link was re-pointed to was removed")
	}
	if _, ok := session.ReadMeta("shother"); !ok {
		t.Fatal("the other worktree's shell was trashed")
	}
}

// Through a link, the guards see what they see on the worktree's own path: a session whose cwd is
// in the worktree by way of another link refuses the delete while it runs, and while it is locked.
func TestDeletingALinkToAWorktreeKeepsItsGuards(t *testing.T) {
	e := tombstoneSetup(t)
	for _, d := range []string{"nested", "sub"} {
		if err := os.MkdirAll(filepath.Join(e.wt, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(e.home, "repos", "wtalias")
	if err := os.Symlink(e.wt, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(e.home, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	jump := filepath.Join(e.home, "other", "jump")
	if err := os.Symlink(filepath.Join(e.wt, "nested"), jump); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shjump2", Dir: jump + "/../sub", Kind: session.KindShell})
	tmuxSays(t, "case \"$1\" in list-sessions) echo "+session.TmuxPrefix+"shjump2; exit 0;; esac\necho 'no server running on /tmp/x' >&2\nexit 1\n")
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/wtalias?force=true", http.StatusConflict); got != errCodeSessionsRunningDelete {
		t.Fatalf("running = %q", got)
	}
	session.WriteMeta(session.Meta{Name: "shjump2", Dir: jump + "/../sub", Kind: session.KindShell, Locked: true})
	tmuxSays(t, tmuxNoServer)
	if got := errCodeOf(t, e.srv, "DELETE", "/repos/wtalias?force=true", http.StatusForbidden); got != errCodeLockedSessions {
		t.Fatalf("locked = %q", got)
	}
	if !gitx.IsGitRepo(e.wt) {
		t.Fatal("a refused delete removed the worktree")
	}
}

// A delete whose client was shown the sessions settles none it was not shown, even one that comes
// into the space by its own path while the delete runs (restored from the trash, say). Without the
// list (an older client) such a session is settled as before.
func TestDeleteSpaceWithExpectSettlesOnlyWhatWasShown(t *testing.T) {
	for _, withExpect := range []bool{true, false} {
		t.Run(strconv.FormatBool(withExpect), func(t *testing.T) {
			e := spaceDeleteSetup(t)
			sp := newSpace(t, "Arrivals")
			tmuxSays(t, tmuxNoServer)
			prev := spaceAfterManifest
			t.Cleanup(func() { spaceAfterManifest = prev })
			spaceAfterManifest = func(string) {
				session.WriteMeta(session.Meta{Name: "shcame1", Dir: sp.Dir, Kind: session.KindShell})
			}
			path := "/spaces/" + sp.Folder
			if withExpect {
				path += "?expect="
			}
			do(t, e.srv, "DELETE", path, nil, http.StatusOK, nil)
			_, listed := session.ReadMeta("shcame1")
			if withExpect && !listed {
				t.Fatal("a session the dialog never showed was trashed")
			}
			if !withExpect && listed {
				t.Fatal("without a list, a session spelt inside the space was left listed")
			}
		})
	}
}

// A link classified as a worktree's at the entry is a worktree for the whole delete: when the same
// question cannot be answered again inside the gate (git failing), the delete is refused, rather
// than removing the worktree as a plain folder without its status or tombstone.
func TestDeletingALinkToAWorktreeRefusesWhenGitStopsAnswering(t *testing.T) {
	e := tombstoneSetup(t)
	alias := filepath.Join(e.home, "repos", "wtalias")
	if err := os.Symlink(e.wt, alias); err != nil {
		t.Fatal(err)
	}
	tmuxSays(t, tmuxNoServer)
	path := os.Getenv("PATH")
	empty := t.TempDir()
	restore := gitx.SetDeleteStepHook(func(step, dir string) {
		if step == "pre-gate" {
			_ = os.Setenv("PATH", empty)
		}
	})
	defer restore()
	code := httpStatus(t, e.srv, "DELETE", "/repos/wtalias?force=true", nil)
	_ = os.Setenv("PATH", path)
	if code != http.StatusServiceUnavailable {
		t.Fatalf("delete with git gone = %d, want 503", code)
	}
	if got, _ := os.ReadFile(filepath.Join(e.wt, "f")); string(got) != "edited" {
		t.Fatalf("the uncommitted edit is gone: %q", got)
	}
	if m, ok := session.ReadMeta("aiaaaa1"); !ok || m.Archived {
		t.Fatalf("the worktree's session was settled: %+v %v", m, ok)
	}
}

// With the repositories folder itself behind a link, a delete through an alias records the
// worktree's physical path, which a restore accepts as the same entry, and brings the worktree and
// its AI session back.
func TestDeletingALinkToAWorktreeUnderALinkedReposRestores(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	if err := os.MkdirAll(filepath.Join(home, "repo-disk"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "repo-disk"), filepath.Join(home, "repos")); err != nil {
		t.Fatal(err)
	}
	mux := trashMux()
	mux.HandleFunc("GET /cleanup/archives", handleListCleanupArchives)
	mux.HandleFunc("GET /repos/{name}/recreate", handleRecreatePlan)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	parent := filepath.Join(home, "repos", "app")
	gitInit(t, parent)
	wt, err := gitx.EnsureWorktree(parent, "main", "wt-x", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "committed.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitAt(t, wt, "add", "-A")
	gitAt(t, wt, "commit", "-q", "-m", "x")
	if err := os.Symlink(wt, filepath.Join(home, "repos", "wtalias")); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "ailnk01", Dir: wt, Kind: session.KindClaude})
	tmuxSays(t, tmuxNoServer)

	do(t, srv, "DELETE", "/repos/wtalias?force=true", nil, http.StatusOK, nil)
	arcs := worktreeArchives(t, srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil {
		t.Fatalf("archives = %+v", arcs)
	}
	if want := filepath.Join(home, "repo-disk", filepath.Base(wt)); arcs[0].Worktree.Path != want {
		t.Fatalf("tombstone path = %q, want the physical %q", arcs[0].Worktree.Path, want)
	}
	var plan recreatePlan
	do(t, srv, "GET", "/repos/"+filepath.Base(wt)+"/recreate", nil, http.StatusOK, &plan)
	if len(plan.Candidates) == 0 || plan.Candidates[0].Source != gitx.RecreateDeleted {
		t.Fatalf("recreate plan = %+v, want the deleted state first", plan)
	}
	do(t, srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if !gitx.IsGitRepo(wt) {
		t.Fatal("the worktree did not come back")
	}
	if m, _ := session.ReadMeta("ailnk01"); m.Archived {
		t.Fatal("the worktree's AI session is still on the shelf")
	}
}

// Without force the status is read too, on the worktree the link named when the delete began: a
// link re-pointed to a dirty worktree while the status runs neither refuses nor removes that one.
func TestDeletingALinkToAWorktreeReadsTheStatusOfTheFirstTarget(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e := spaceDeleteSetup(t)
	parent := filepath.Join(e.home, "repos", "app")
	gitInit(t, parent)
	clean, err := gitx.EnsureWorktree(parent, "main", "wt-a", "")
	if err != nil {
		t.Fatal(err)
	}
	dirty, err := gitx.EnsureWorktree(parent, "main", "wt-b", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirty, "work.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(e.home, "repos", "wtalias")
	if err := os.Symlink(clean, alias); err != nil {
		t.Fatal(err)
	}
	tmuxSays(t, tmuxNoServer)
	ran := false
	restore := gitx.SetDeleteStepHook(func(step, dir string) {
		if step == "status" {
			ran = true
			_ = os.Remove(alias)
			_ = os.Symlink(dirty, alias)
		}
	})
	defer restore()
	do(t, e.srv, "DELETE", "/repos/wtalias", nil, http.StatusOK, nil)
	if !ran {
		t.Fatal("the status step did not run")
	}
	if gitx.IsGitRepo(clean) {
		t.Fatal("the clean worktree the link named is still there")
	}
	if b, _ := os.ReadFile(filepath.Join(dirty, "work.txt")); string(b) != "mine" {
		t.Fatal("the dirty worktree lost its work")
	}
}

// The physical path a link resolved to is what every step runs on: ~/repos re-pointed to another
// disk holding a worktree of the same name while the delete runs sends no step there.
func TestDeletingALinkToAWorktreeIgnoresTheReposRootRepointed(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e := spaceDeleteSetup(t)
	diskA, diskB := filepath.Join(e.home, "disk-a"), filepath.Join(e.home, "disk-b")
	for _, d := range []string{diskA, diskB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repos := filepath.Join(e.home, "repos")
	if err := os.Symlink(diskA, repos); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(repos, "app")
	gitInit(t, parent)
	wt, err := gitx.EnsureWorktree(parent, "main", "wt-x", "")
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(diskB, filepath.Base(wt))
	gitAt(t, parent, "worktree", "add", "-q", "-b", "wt-b", other)
	if err := os.WriteFile(filepath.Join(other, "work.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(wt, filepath.Join(repos, "wtalias")); err != nil {
		t.Fatal(err)
	}
	tmuxSays(t, tmuxNoServer)
	moved := false
	restore := gitx.SetDeleteStepHook(func(step, dir string) {
		if step == "git-remove" && !moved {
			moved = true
			_ = os.Remove(repos)
			_ = os.Symlink(diskB, repos)
		}
	})
	defer restore()
	code := httpStatus(t, e.srv, "DELETE", "/repos/wtalias?force=true", nil)
	if !moved {
		t.Fatalf("the remove step was not reached (delete = %d)", code)
	}
	if b, _ := os.ReadFile(filepath.Join(other, "work.txt")); string(b) != "mine" {
		t.Fatalf("the worktree on the other disk lost its work (delete = %d)", code)
	}
	if !gitx.IsGitRepo(other) {
		t.Fatalf("the worktree on the other disk was removed (delete = %d)", code)
	}
}

// A tombstone holding the physical path is restored there, the path its check accepted: ~/repos
// re-pointed after that check sends the worktree nowhere else.
func TestRestoreOfAPhysicalTombstoneStaysOnItsPath(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	diskA, diskB := filepath.Join(home, "disk-a"), filepath.Join(home, "disk-b")
	for _, d := range []string{diskA, diskB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	repos := filepath.Join(home, "repos")
	if err := os.Symlink(diskA, repos); err != nil {
		t.Fatal(err)
	}
	mux := trashMux()
	mux.HandleFunc("GET /cleanup/archives", handleListCleanupArchives)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	parent := filepath.Join(repos, "app")
	gitInit(t, parent)
	wt, err := gitx.EnsureWorktree(parent, "main", "wt-x", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "committed.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitAt(t, wt, "add", "-A")
	gitAt(t, wt, "commit", "-q", "-m", "x")
	if err := os.Symlink(wt, filepath.Join(repos, "wtalias")); err != nil {
		t.Fatal(err)
	}
	tmuxSays(t, tmuxNoServer)
	do(t, srv, "DELETE", "/repos/wtalias?force=true", nil, http.StatusOK, nil)
	arcs := worktreeArchives(t, srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil {
		t.Fatalf("archives = %+v", arcs)
	}
	physical := filepath.Join(diskA, filepath.Base(wt))
	if arcs[0].Worktree.Path != physical {
		t.Fatalf("tombstone path = %q, want %q", arcs[0].Worktree.Path, physical)
	}
	prev := worktreeRestoreChecked
	t.Cleanup(func() { worktreeRestoreChecked = prev })
	worktreeRestoreChecked = func() {
		_ = os.Remove(repos)
		_ = os.Symlink(diskB, repos)
	}
	do(t, srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if !gitx.IsGitRepo(physical) {
		t.Fatal("the worktree did not come back where it was")
	}
	if _, err := os.Lstat(filepath.Join(diskB, filepath.Base(wt))); !os.IsNotExist(err) {
		t.Fatalf("a worktree was made on the other disk: %v", err)
	}
}

// linkedReposSetup is a home whose ~/repos is a link to disk-a, holding the clone app and its
// worktree, with a second worktree of the same clone and folder name on disk-b that holds
// uncommitted work. repoint moves ~/repos over to disk-b.
type linkedRepos struct {
	srv                  *httptest.Server
	repos, diskA, diskB  string
	parent, wt, physical string // parent and wt as spelt under ~/repos; physical is wt on disk-a
	other                string // the worktree on disk-b
}

func linkedReposSetup(t *testing.T) linkedRepos {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	l := linkedRepos{repos: filepath.Join(home, "repos"), diskA: filepath.Join(home, "disk-a"), diskB: filepath.Join(home, "disk-b")}
	for _, d := range []string{l.diskA, l.diskB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(l.diskA, l.repos); err != nil {
		t.Fatal(err)
	}
	mux := trashMux()
	mux.HandleFunc("GET /cleanup/archives", handleListCleanupArchives)
	mux.HandleFunc("GET /repos/{name}/recreate", handleRecreatePlan)
	mux.HandleFunc("POST /sessions/{name}/lock", sessionx.HandleSessionLock)
	l.srv = httptest.NewServer(mux)
	t.Cleanup(l.srv.Close)
	l.parent = filepath.Join(l.repos, "app")
	gitInit(t, l.parent)
	wt, err := gitx.EnsureWorktree(l.parent, "main", "wt-x", "")
	if err != nil {
		t.Fatal(err)
	}
	l.wt, l.physical = wt, filepath.Join(l.diskA, filepath.Base(wt))
	l.other = filepath.Join(l.diskB, filepath.Base(wt))
	gitAt(t, l.parent, "worktree", "add", "-q", "-b", "wt-b", l.other)
	if err := os.WriteFile(filepath.Join(l.other, "work.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l linkedRepos) repoint(t *testing.T) {
	t.Helper()
	if err := os.Remove(l.repos); err != nil {
		t.Error(err)
	}
	if err := os.Symlink(l.diskB, l.repos); err != nil {
		t.Error(err)
	}
}

// An ordinary delete of ~/repos/<name> resolves its path once, at the start: ~/repos re-pointed to a
// disk holding another worktree of the same clone and name, at any step after that, sends no later
// step there. The first worktree goes, into the trash; the other one keeps its uncommitted work, which
// would otherwise refuse the unforced delete or be lost with the forced one.
func TestDeletingAWorktreeIgnoresTheReposRootRepointed(t *testing.T) {
	for _, step := range []string{"pre-gate", "pre-mark", "status", "tombstone", "trash-shell", "git-remove"} {
		t.Run(step, func(t *testing.T) {
			l := linkedReposSetup(t)
			tmuxSays(t, tmuxNoServer)
			moved := false
			restore := gitx.SetDeleteStepHook(func(s, _ string) {
				if s == step && !moved {
					moved = true
					l.repoint(t)
				}
			})
			defer restore()
			query := "" // the status runs without force only
			if step == "git-remove" {
				query = "?force=true"
			}
			code := httpStatus(t, l.srv, "DELETE", "/repos/"+filepath.Base(l.wt)+query, nil)
			if !moved {
				t.Fatalf("the %s step was not reached (delete = %d)", step, code)
			}
			if b, _ := os.ReadFile(filepath.Join(l.other, "work.txt")); string(b) != "mine" || !gitx.IsGitRepo(l.other) {
				t.Fatalf("the worktree on the other disk was touched (delete = %d)", code)
			}
			if code != http.StatusOK {
				t.Fatalf("delete = %d, want 200", code)
			}
			if _, err := os.Lstat(l.physical); !os.IsNotExist(err) {
				t.Fatalf("the worktree the delete began on is still there: %v", err)
			}
			arcs := worktreeArchives(t, l.srv)
			if len(arcs) != 1 || arcs[0].Worktree == nil || arcs[0].Worktree.Path != l.physical {
				t.Fatalf("archives = %+v, want one of %q", arcs, l.physical)
			}
		})
	}
}

// A plain clone is removed as a folder, with no git to refuse the wrong one: it too goes by the path
// resolved first, whether the disk ~/repos leads to by then holds a clone of that name or none.
func TestDeletingACloneIgnoresTheReposRootRepointed(t *testing.T) {
	for _, tc := range []struct {
		step  string
		other bool
	}{{"remove", true}, {"pre-mark", false}} {
		t.Run(tc.step, func(t *testing.T) {
			l := linkedReposSetup(t)
			solo := filepath.Join(l.diskA, "solo")
			other := filepath.Join(l.diskB, "solo")
			gitInit(t, solo)
			if tc.other {
				gitInit(t, other)
			}
			tmuxSays(t, tmuxNoServer)
			moved := false
			restore := gitx.SetDeleteStepHook(func(s, _ string) {
				if s == tc.step && !moved {
					moved = true
					l.repoint(t)
				}
			})
			defer restore()
			do(t, l.srv, "DELETE", "/repos/solo", nil, http.StatusOK, nil)
			if !moved {
				t.Fatalf("the %s step was not reached", tc.step)
			}
			if gitx.IsGitRepo(other) != tc.other {
				t.Fatal("the clone on the other disk was removed")
			}
			if _, err := os.Lstat(solo); !os.IsNotExist(err) {
				t.Fatalf("the clone the delete began on is still there: %v", err)
			}
		})
	}
}

// With ~/repos a link that stays put, sessions are spelt under it while the delete runs on the
// physical path: every one of them is settled (one that came into the folder while the delete ran
// included), a lock on that one is refused meanwhile, and the restore and the recreate plan find the
// worktree by its name.
func TestDeletingAWorktreeUnderALinkedReposSettlesAndRestores(t *testing.T) {
	l := linkedReposSetup(t)
	if err := os.WriteFile(filepath.Join(l.wt, "committed.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitAt(t, l.wt, "add", "-A")
	gitAt(t, l.wt, "commit", "-q", "-m", "x")
	session.WriteMeta(session.Meta{Name: "aiordn1", Dir: l.wt, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: "shordn1", Dir: l.wt, Kind: session.KindShell})
	tmuxSays(t, tmuxNoServer)
	ran := false
	restore := gitx.SetDeleteStepHook(func(s, _ string) {
		if s == "git-remove" {
			ran = true
			session.WriteMeta(session.Meta{Name: "shlate1", Dir: l.wt, Kind: session.KindShell})
			if !gitx.SessionUnderDeletion("shlate1", l.wt) {
				t.Error("a session spelt under ~/repos is not seen as under the delete")
			}
			if code := httpStatus(t, l.srv, "POST", "/sessions/shlate1/lock", map[string]any{"locked": true}); code != http.StatusConflict {
				t.Errorf("a lock during the delete = %d, want 409", code)
			}
		}
	})
	defer restore()
	do(t, l.srv, "DELETE", "/repos/"+filepath.Base(l.wt)+"?force=true", nil, http.StatusOK, nil)
	if !ran {
		t.Fatal("the remove step was not reached")
	}
	for _, n := range []string{"shordn1", "shlate1"} {
		if _, ok := session.ReadMeta(n); ok {
			t.Errorf("the removed worktree's shell %s was left listed", n)
		}
	}
	if m, _ := session.ReadMeta("aiordn1"); !m.Archived {
		t.Error("the removed worktree's AI session was left listed")
	}
	arcs := worktreeArchives(t, l.srv)
	if len(arcs) != 1 || arcs[0].Worktree == nil || arcs[0].Worktree.Path != l.physical || !slices.Contains(arcs[0].Worktree.Shelved, "aiordn1") {
		t.Fatalf("archives = %+v, want one of %q with the AI session on its shelf list", arcs, l.physical)
	}
	var plan recreatePlan
	do(t, l.srv, "GET", "/repos/"+filepath.Base(l.wt)+"/recreate", nil, http.StatusOK, &plan)
	if len(plan.Candidates) == 0 || plan.Candidates[0].Source != gitx.RecreateDeleted {
		t.Fatalf("recreate plan = %+v, want the deleted state first", plan)
	}
	do(t, l.srv, "POST", "/cleanup/archives/"+arcs[0].ID+"/restore", nil, http.StatusOK, nil)
	if !gitx.IsGitRepo(l.wt) {
		t.Fatal("the worktree did not come back")
	}
	if m, _ := session.ReadMeta("aiordn1"); m.Archived {
		t.Fatal("the worktree's AI session is still on the shelf")
	}
}

// The guards see a session spelt under a linked ~/repos while the delete goes by the physical path:
// one running there, or locked, refuses the delete with nothing changed.
func TestDeletingAWorktreeUnderALinkedReposKeepsItsGuards(t *testing.T) {
	l := linkedReposSetup(t)
	path := "/repos/" + filepath.Base(l.wt) + "?force=true"
	session.WriteMeta(session.Meta{Name: "aiguard", Dir: l.wt, Kind: session.KindClaude})
	tmuxRunning(t, "aiguard")
	if got := errCodeOf(t, l.srv, "DELETE", path, http.StatusConflict); got != errCodeSessionsRunningDelete {
		t.Fatalf("running = %q", got)
	}
	session.WriteMeta(session.Meta{Name: "aiguard", Dir: l.wt, Kind: session.KindClaude, Locked: true})
	tmuxSays(t, tmuxNoServer)
	if got := errCodeOf(t, l.srv, "DELETE", path, http.StatusForbidden); got != errCodeLockedSessions {
		t.Fatalf("locked = %q", got)
	}
	if m, _ := session.ReadMeta("aiguard"); m.Archived || !gitx.IsGitRepo(l.physical) || len(worktreeArchives(t, l.srv)) != 0 {
		t.Fatal("a refused delete changed the worktree or its session")
	}
}

// A link that is not to a worktree, under a linked ~/repos, goes as the link alone, and the
// sessions spelt through it are settled, one the client asked to stop among them.
func TestDeletingAPlainLinkUnderALinkedReposSettlesItsSessions(t *testing.T) {
	l := linkedReposSetup(t)
	target := filepath.Join(l.diskB, "elsewhere")
	gitInit(t, target)
	alias := filepath.Join(l.repos, "plain")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "shplain", Dir: alias, Kind: session.KindShell})
	session.WriteMeta(session.Meta{Name: "shtargt", Dir: target, Kind: session.KindShell})
	session.WriteMeta(session.Meta{Name: "aiplain", Dir: alias, Kind: session.KindClaude})
	running := tmuxRunning(t, "aiplain")
	do(t, l.srv, "DELETE", "/repos/plain?stop=aiplain", nil, http.StatusOK, nil)
	if running("aiplain") {
		t.Fatal("the session named in stop still runs")
	}
	if m, _ := session.ReadMeta("aiplain"); !m.Archived {
		t.Fatal("the stopped session spelt through the link was left listed")
	}
	if _, err := os.Lstat(alias); !os.IsNotExist(err) {
		t.Fatalf("the link is still there: %v", err)
	}
	if !gitx.IsGitRepo(target) {
		t.Fatal("what the link pointed at was removed")
	}
	if _, ok := session.ReadMeta("shplain"); ok {
		t.Fatal("the session spelt through the link was left listed")
	}
	if _, ok := session.ReadMeta("shtargt"); !ok {
		t.Fatal("the session of what the link pointed at was trashed")
	}
}
