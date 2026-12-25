package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/managed"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// unfinishedEnv is spaceDeleteSetup with a start route and a tmux that runs nothing and logs what
// it is asked.
func unfinishedEnv(t *testing.T) (e spaceEnv, tmuxLog string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("a read-only directory does not stop root")
	}
	e = spaceDeleteSetup(t)
	tmuxLog = filepath.Join(t.TempDir(), "log")
	tmuxSays(t, "printf '%s\\n' \"$*\" >> "+tmuxLog+"\n"+tmuxNoServer)
	t.Cleanup(func() { _ = os.Chmod(session.MetaDir(), 0o700) })
	return e, tmuxLog
}

// metasReadOnly makes every meta write fail (or work again).
func metasReadOnly(t *testing.T, on bool) {
	t.Helper()
	mode := os.FileMode(0o700)
	if on {
		mode = 0o500
	}
	if err := os.Chmod(session.MetaDir(), mode); err != nil {
		t.Error(err)
	}
}

// subdirSession is a stopped session at home whose Subdir lies in dir: with dir gone, its fallback
// is home.
func subdirSession(t *testing.T, home, name, dir, driver string) session.Meta {
	t.Helper()
	rel, err := filepath.Rel(home, filepath.Join(dir, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: name, Dir: home, Subdir: filepath.ToSlash(rel), Kind: session.KindCodex, Driver: driver}
	session.WriteMeta(m)
	return m
}

// deleteFailingToShelve deletes the space sp holds with every shelf write failing.
func deleteFailingToShelve(t *testing.T, e spaceEnv, folder string) (archive string) {
	t.Helper()
	old := spaceAfterManifest
	defer func() { spaceAfterManifest = old }()
	spaceAfterManifest = func(id string) {
		archive = id
		metasReadOnly(t, true)
	}
	if code := errCodeOf(t, e.srv, "DELETE", "/spaces/"+folder, http.StatusInternalServerError); code != errCodeSpaceSessionsSettleFailed {
		t.Fatalf("delete code = %q, want %q", code, errCodeSpaceSessionsSettleFailed)
	}
	metasReadOnly(t, false)
	return archive
}

// startCode presses start on the session and answers the refusal's code, "" when it was not refused
// by one.
func startCode(t *testing.T, name string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions/{name}/start", sessionx.HandleStartSession)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	_, raw := roundtrip(t, srv, "POST", "/sessions/"+name+"/start", nil)
	return spaceErrorCode(raw)
}

func spaceErrorCode(raw []byte) string {
	_, rest, ok := strings.Cut(string(raw), `"code":"`)
	if !ok {
		return ""
	}
	code, _, _ := strings.Cut(rest, `"`)
	return code
}

const deleteUnfinished = "delete_unfinished"

// wantHeld fails unless both a start and the Managed reconcile's reservation refuse m, and no pane
// was opened for it.
func wantHeld(t *testing.T, what string, m session.Meta, tmuxLog string) {
	t.Helper()
	if code := startCode(t, m.Name); code != deleteUnfinished {
		t.Errorf("%s: start = %q, want %q", what, code, deleteUnfinished)
	}
	release, err := managed.ReserveLaunch(m)
	if release != nil {
		release()
	}
	var ref *sessionx.StartRefusalError
	if !errors.As(err, &ref) || ref.Ref.Code != deleteUnfinished {
		t.Errorf("%s: reconcile reservation = %v, want %s", what, err, deleteUnfinished)
	}
	if log, _ := os.ReadFile(tmuxLog); strings.Contains(string(log), "new-session") {
		t.Errorf("%s: a pane was opened: %s", what, log)
	}
}

// wantFree fails when a launch of m cannot reserve its folder.
func wantFree(t *testing.T, what string, m session.Meta) {
	t.Helper()
	release, err := managed.ReserveLaunch(m)
	if err != nil {
		t.Fatalf("%s: still refused: %v", what, err)
	}
	release()
}

func unfinishedFiles(t *testing.T) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(paths.AgentStateDir(), "unfinished-deletes", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

// The folder is gone and the shelf write failed (#6388): the session is not started at home, now or
// after a restart, and the restart shelves it.
func TestSessionLeftByAFailedShelfWriteIsNotStartedElsewhere(t *testing.T) {
	for _, driver := range []string{"", session.DriverManaged} {
		t.Run("driver="+driver, func(t *testing.T) {
			e, tmuxLog := unfinishedEnv(t)
			sp := newSpace(t, "Gone")
			writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
			m := subdirSession(t, e.home, "aileft1", sp.Dir, driver)
			deleteFailingToShelve(t, e, sp.Folder)
			if m.CWD() != e.home {
				t.Fatalf("fixture: the fallback is %q, want home", m.CWD())
			}
			wantHeld(t, "after the delete", m, tmuxLog)

			gitx.LoadUnfinishedDeletes()
			wantHeld(t, "after a restart", m, tmuxLog)

			// A retry that fails too leaves it refused.
			metasReadOnly(t, true)
			gitx.RetryUnfinishedDeletes()
			metasReadOnly(t, false)
			wantHeld(t, "after a failed retry", m, tmuxLog)

			gitx.LoadUnfinishedDeletes()
			gitx.RetryUnfinishedDeletes()
			if cur, ok := session.ReadMeta(m.Name); !ok || !cur.Archived {
				t.Fatalf("the retry did not shelve the session: %+v, present %v", cur, ok)
			}
			if n := unfinishedFiles(t); n != 0 {
				t.Fatalf("%d records left after everything was settled", n)
			}
		})
	}
}

// The same for a working copy, whose delete shelves at a step of its own.
func TestRepoDeleteRecordsWhatItCouldNotShelve(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e, tmuxLog := unfinishedEnv(t)
	dir := filepath.Join(e.home, "repos", "app")
	gitInit(t, dir)
	writeAt(t, filepath.Join(dir, "sub", "f.md"), "x")
	m := subdirSession(t, e.home, "aileft2", dir, "")
	restore := gitx.SetDeleteStepHook(func(step, _ string) {
		if step == "shelve" {
			metasReadOnly(t, true)
		}
	})
	defer restore()
	if code := errCodeOf(t, e.srv, "DELETE", "/repos/app?force=1", http.StatusInternalServerError); code != "delete_failed" {
		t.Fatalf("delete code = %q", code)
	}
	metasReadOnly(t, false)
	if session.DirExists(dir) {
		t.Fatal("fixture: the working copy is still there")
	}
	gitx.LoadUnfinishedDeletes()
	wantHeld(t, "after a restart", m, tmuxLog)
}

// Shelving the session by hand settles it, and taking it off the shelf again is a decision a later
// retry leaves alone.
func TestShelvingByHandSettlesAnUnfinishedDelete(t *testing.T) {
	e, _ := unfinishedEnv(t)
	sp := newSpace(t, "ByHand")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	m := subdirSession(t, e.home, "aihand1", sp.Dir, "")
	deleteFailingToShelve(t, e, sp.Folder)
	do(t, e.srv, "POST", "/sessions/"+m.Name+"/archive", nil, http.StatusOK, nil)
	if _, ok := sessionx.RestoreSession(m.Name); !ok {
		t.Fatal("the session did not come off the shelf")
	}
	wantFree(t, "off the shelf", m)
	gitx.LoadUnfinishedDeletes()
	gitx.RetryUnfinishedDeletes()
	if cur, _ := session.ReadMeta(m.Name); cur.Archived {
		t.Fatal("the retry shelved a session its member had taken off the shelf")
	}
}

// Restoring the folder from the trash ends the delete: the session starts in it again, and no retry
// shelves it.
func TestRestoredFolderReleasesItsUnsettledSessions(t *testing.T) {
	e, tmuxLog := unfinishedEnv(t)
	sp := newSpace(t, "Back")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	m := subdirSession(t, e.home, "aiback1", sp.Dir, "")
	id := deleteFailingToShelve(t, e, sp.Folder)
	wantHeld(t, "before the restore", m, tmuxLog)
	do(t, e.srv, "POST", "/cleanup/archives/"+id+"/restore", nil, http.StatusOK, nil)
	wantFree(t, "after the restore", m)
	if n := unfinishedFiles(t); n != 0 {
		t.Fatalf("the restore left %d records", n)
	}
	gitx.LoadUnfinishedDeletes()
	gitx.RetryUnfinishedDeletes()
	if cur, _ := session.ReadMeta(m.Name); cur.Archived {
		t.Fatal("the retry shelved a session whose folder is back")
	}
}

// An Agent that dies between the record and the removal has deleted nothing, so its sessions are
// left alone; one that dies after the removal has the rest done at the next start.
func TestRestartInsideADelete(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove bool
	}{{"before the removal", false}, {"after the removal", true}} {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := unfinishedEnv(t)
			sp := newSpace(t, "Dies")
			// "sub" is missing from the start, which on its own is no reason to refuse or shelve.
			m := subdirSession(t, e.home, "aidies1", sp.Dir, "")
			func() {
				defer func() { _ = recover() }()
				_, _ = gitx.RemoveWithShellTrash(sp.Dir, []session.Meta{m}, func() error {
					if tc.remove {
						if err := os.RemoveAll(sp.Dir); err != nil {
							t.Error(err)
						}
					}
					panic("the Agent dies here")
				})
			}()
			if n := unfinishedFiles(t); n != 1 {
				t.Fatalf("%d records on disk while the folder is removed, want 1", n)
			}
			gitx.LoadUnfinishedDeletes()
			if !tc.remove {
				// The reconcile runs beside the retry, and may come first.
				wantFree(t, "folder never taken, before the retry", m)
			}
			gitx.RetryUnfinishedDeletes()
			if cur, _ := session.ReadMeta(m.Name); cur.Archived != tc.remove {
				t.Fatalf("archived = %v, want %v", cur.Archived, tc.remove)
			}
			if n := unfinishedFiles(t); n != 0 {
				t.Fatalf("%d records left", n)
			}
		})
	}
}

// A delete that cannot write its sessions down removes nothing, and one with no session to settle
// needs no record.
func TestDeleteThatCannotBeRecordedRemovesNothing(t *testing.T) {
	e, _ := unfinishedEnv(t)
	sp, empty := newSpace(t, "Kept"), newSpace(t, "Empty")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	m := subdirSession(t, e.home, "aikept1", sp.Dir, "")
	writeAt(t, filepath.Join(paths.AgentStateDir(), "unfinished-deletes"), "in the way")
	if code := errCodeOf(t, e.srv, "DELETE", "/spaces/"+sp.Folder, http.StatusInternalServerError); code != errCodeSpaceTrashFailed {
		t.Fatalf("delete code = %q, want %q", code, errCodeSpaceTrashFailed)
	}
	if b, _ := os.ReadFile(filepath.Join(sp.Dir, "sub", "f.md")); string(b) != "x" {
		t.Fatal("the space was changed")
	}
	if n := len(spaceArchives(t, e.srv)); n != 0 {
		t.Fatalf("%d trash entries left", n)
	}
	if cur, _ := session.ReadMeta(m.Name); cur.Archived {
		t.Fatal("the session was shelved")
	}
	wantFree(t, "after the refused delete", m)
	do(t, e.srv, "DELETE", "/spaces/"+empty.Folder, nil, http.StatusOK, nil)
}

// A removal that fails with the folder still there leaves no record; one that fails with it gone
// keeps it.
func TestFailedRemovalKeepsTheRecordOnlyWhenTheFolderIsGone(t *testing.T) {
	e, tmuxLog := unfinishedEnv(t)
	for _, gone := range []bool{false, true} {
		sp := newSpace(t, "Half")
		writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
		m := subdirSession(t, e.home, "aihalf1", sp.Dir, "")
		_, err := gitx.RemoveWithShellTrash(sp.Dir, []session.Meta{m}, func() error {
			if gone {
				_ = os.RemoveAll(sp.Dir)
			}
			return errors.New("the removal failed")
		})
		if err == nil {
			t.Fatal("the failure was not reported")
		}
		if gone {
			wantHeld(t, "folder gone", m, tmuxLog)
		} else {
			wantFree(t, "folder kept", m)
			if n := unfinishedFiles(t); n != 0 {
				t.Fatalf("%d records left", n)
			}
		}
	}
}

// A worktree is kept the same way, with no trash entry, and the answer does not blame git.
func TestWorktreeDeleteThatCannotBeRecordedRemovesNothing(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	e, _ := unfinishedEnv(t)
	app, wt := gitFailureWorktree(t, e.home)
	subdirSession(t, e.home, "aikept2", wt, "")
	writeAt(t, filepath.Join(paths.AgentStateDir(), "unfinished-deletes"), "in the way")
	if code := errCodeOf(t, e.srv, "DELETE", "/repos/app@wt?force=1", http.StatusInternalServerError); code != "delete_failed" {
		t.Fatalf("delete code = %q, want delete_failed", code)
	}
	assertWorktreeKept(t, app, wt)
	if n := len(listCleanupArchives()); n != 0 {
		t.Fatalf("%d trash entries left", n)
	}
}

// A shell in the folder comes back when the delete cannot be recorded. When the removal fails with
// the folder gone it comes back too, is not started, and goes to the trash at the next start.
func TestUnfinishedDeleteOfAShell(t *testing.T) {
	e, tmuxLog := unfinishedEnv(t)
	sp := newSpace(t, "Shell")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	m := subdirSession(t, e.home, "shleft1", sp.Dir, "")
	m.Kind = session.KindShell
	session.WriteMeta(m)
	records := filepath.Join(paths.AgentStateDir(), "unfinished-deletes")
	writeAt(t, records, "in the way")
	errCodeOf(t, e.srv, "DELETE", "/spaces/"+sp.Folder, http.StatusInternalServerError)
	if _, ok := session.ReadMeta(m.Name); !ok || trashHolds(t, m.Name) {
		t.Fatalf("the shell did not come back from the refused delete (present %v)", ok)
	}
	if err := os.Remove(records); err != nil {
		t.Fatal(err)
	}

	_, err := gitx.RemoveWithShellTrash(sp.Dir, []session.Meta{m}, func() error {
		return errors.Join(os.RemoveAll(sp.Dir), errors.New("the removal failed"))
	})
	if _, ok := session.ReadMeta(m.Name); err == nil || !ok {
		t.Fatalf("failed removal = %v, shell present %v", err, ok)
	}
	wantHeld(t, "folder gone", m, tmuxLog)
	gitx.LoadUnfinishedDeletes()
	gitx.RetryUnfinishedDeletes()
	if _, ok := session.ReadMeta(m.Name); ok || !trashHolds(t, m.Name) {
		t.Fatalf("the retry did not trash the shell (present %v)", ok)
	}
	if n := unfinishedFiles(t); n != 0 {
		t.Fatalf("%d records left", n)
	}
}

// Sending the session to the trash settles it: put back from there, it starts, and no retry takes it.
func TestTrashSettlesAnUnfinishedDelete(t *testing.T) {
	e, _ := unfinishedEnv(t)
	sp := newSpace(t, "Trashed")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	m := subdirSession(t, e.home, "aitrash1", sp.Dir, "")
	deleteFailingToShelve(t, e, sp.Folder)
	do(t, e.srv, "DELETE", "/sessions/"+m.Name, nil, http.StatusOK, nil)
	id := ""
	for _, a := range listCleanupArchives() {
		if a.Space == nil {
			id = a.ID
		}
	}
	do(t, e.srv, "POST", "/cleanup/archives/"+id+"/restore", nil, http.StatusOK, nil)
	wantFree(t, "back from the trash", m)
	gitx.LoadUnfinishedDeletes()
	gitx.RetryUnfinishedDeletes()
	if cur, ok := session.ReadMeta(m.Name); !ok || cur.Archived {
		t.Fatalf("the retry took the session again: %+v, present %v", cur, ok)
	}
}

// A new folder at the path holds nothing back, whoever made it, and the retry leaves its sessions
// alone. A session of the folder itself needs only the folder; one at home needs its Subdir too.
func TestFolderMadeAgainReleasesItsUnsettledSessions(t *testing.T) {
	e, tmuxLog := unfinishedEnv(t)
	sp := newSpace(t, "Again")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	athome := subdirSession(t, e.home, "aiagain1", sp.Dir, "")
	inside := session.Meta{Name: "aiagain2", Dir: sp.Dir, Subdir: "sub", Kind: session.KindCodex}
	session.WriteMeta(inside)
	deleteFailingToShelve(t, e, sp.Folder)
	wantHeld(t, "folder gone", inside, tmuxLog)

	if err := os.Mkdir(sp.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantFree(t, "folder there without its subdir", inside)
	wantHeld(t, "subdir still missing", athome, tmuxLog)
	if err := os.Mkdir(filepath.Join(sp.Dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantFree(t, "subdir there again", athome)

	gitx.LoadUnfinishedDeletes()
	// A session starting in the new folder does not keep the old record alive.
	release, err := managed.ReserveLaunch(inside)
	if err != nil {
		t.Fatal(err)
	}
	gitx.RetryUnfinishedDeletes()
	release()
	for _, n := range []string{athome.Name, inside.Name} {
		if cur, _ := session.ReadMeta(n); cur.Archived {
			t.Errorf("the retry shelved %s, whose folder is there", n)
		}
	}
	if n := unfinishedFiles(t); n != 0 {
		t.Fatalf("%d records left", n)
	}
}

// A session whose link was pointed at another folder since is no longer the delete's to settle.
func TestRetryLeavesASessionThatMovedAway(t *testing.T) {
	e, _ := unfinishedEnv(t)
	sp, other := newSpace(t, "Left"), newSpace(t, "Other")
	writeAt(t, filepath.Join(sp.Dir, "sub", "f.md"), "x")
	link := filepath.Join(e.home, "alias")
	if err := os.Symlink(sp.Dir, link); err != nil {
		t.Fatal(err)
	}
	m := subdirSession(t, e.home, "aimoved1", link, "")
	deleteFailingToShelve(t, e, sp.Folder)
	if err := errors.Join(os.Remove(link), os.Symlink(other.Dir, link)); err != nil {
		t.Fatal(err)
	}
	wantFree(t, "before the restart", m)
	gitx.LoadUnfinishedDeletes()
	gitx.RetryUnfinishedDeletes()
	if cur, _ := session.ReadMeta(m.Name); cur.Archived {
		t.Fatal("the retry shelved a session that lives in another folder now")
	}
}
