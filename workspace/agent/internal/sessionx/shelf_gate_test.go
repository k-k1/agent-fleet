package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func errCodeOf(t *testing.T, body []byte) string {
	t.Helper()
	var b struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(body, &b)
	return b.Error.Code
}

// lastArchivedEvent is the archived flag of the last lineage "archived" row for name.
func lastArchivedEvent(t *testing.T, name string) (archived, found bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(paths.AgentStateDir(), "fleet-graph", "lineage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ln := range strings.Split(string(b), "\n") {
		var row struct {
			Ev       string `json:"ev"`
			Name     string `json:"name"`
			Archived *bool  `json:"archived"`
		}
		if json.Unmarshal([]byte(ln), &row) != nil || row.Ev != "archived" || row.Name != name || row.Archived == nil {
			continue
		}
		archived, found = *row.Archived, true
	}
	return archived, found
}

// A start never launches a session that is on the shelf, whoever asks for it: it is restored
// first. The scheduler reusing a stopped row it picked before the archive is the automatic case.
func TestStartRefusesAnArchivedSession(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(map[bool]string{false: "person", true: "automatic"}[auto], func(t *testing.T) {
			home := writebackEnv(t)
			const name = "shelf1"
			session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged,
				Archived: true, ArchivedAt: "2026-12-01T00:00:00Z"})
			launched := false
			useLockingDriver(t, session.KindCodex, &lockingDriver{onResume: func() { launched = true }})
			r := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/start", nil)
			r.SetPathValue("name", name)
			if auto {
				r = asAutomaticStart(r)
			}
			w := httptest.NewRecorder()
			HandleStartSession(w, r)
			if w.Code != http.StatusConflict || errCodeOf(t, w.Body.Bytes()) != errCodeSessionArchived {
				t.Fatalf("start = %d %s, want 409 %s", w.Code, w.Body, errCodeSessionArchived)
			}
			if launched {
				t.Fatal("an archived session was launched")
			}
			if m, _ := session.ReadMeta(name); !m.Archived {
				t.Fatal("the refused start took the session off the shelf")
			}
		})
	}
}

// restoreDuringCleanUp runs archive and, the moment its shelf mark is written, a restore of the
// same session. It answers whether the restore had to wait for the clean-up, and fails the test
// if the restore did not finish once the archive returned.
func restoreDuringCleanUp(t *testing.T, name string, archive func()) (waited bool) {
	t.Helper()
	done := make(chan error, 1)
	prev := beforeShelfCleanUp
	t.Cleanup(func() { beforeShelfCleanUp = prev })
	beforeShelfCleanUp = func(n string) {
		if n != name {
			return
		}
		beforeShelfCleanUp = nil
		go func() {
			_, _, err := restoreSession(context.Background(), name, nil)
			done <- err
		}()
		deadline := time.Now().Add(10 * time.Second) // a bound for a hung goroutine, not a timing assumption
		for time.Now().Before(deadline) {
			select {
			case err := <-done:
				done <- err // the restore landed between the mark and the clean-up
				return
			default:
			}
			if lifegate.WritersWaiting(name) == 1 {
				waited = true
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	archive()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("restore: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the restore never finished")
	}
	return waited
}

// assertRestoredLast checks the state a restore that came after the whole archive leaves: the
// session off the shelf, and the graph's last word on it "not archived".
func assertRestoredLast(t *testing.T, name string) {
	t.Helper()
	if m, ok := session.ReadMeta(name); !ok || m.Archived {
		t.Fatalf("meta after the restore: %+v (%v), want it off the shelf", m, ok)
	}
	if archived, found := lastArchivedEvent(t, name); !found || archived {
		t.Fatalf("graph's last archived row = %v (found %v): the archive's clean-up overwrote the restore", archived, found)
	}
}

// A restore that arrives between the single archive's shelf mark and its clean-up waits for the
// clean-up, so the clean-up is never applied to the restored session.
func TestRestoreWaitsForTheArchiveCleanUp(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home := writebackEnv(t)
	const name = "shelfrace1"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude})
	waited := restoreDuringCleanUp(t, name, func() {
		m, _ := session.ReadMeta(name)
		if err := ArchiveSession(m); err != nil {
			t.Fatal(err)
		}
	})
	if !waited {
		t.Fatal("the restore ran between the archive's mark and its clean-up")
	}
	assertRestoredLast(t, name)
}

// The same for the stopped-only bulk archive: its clean-up runs before it lets the gate go.
func TestRestoreWaitsForTheBulkArchiveCleanUp(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home, _ := archiveStoppedEnv(t)
	const name = "shelfrace2"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude})
	waited := restoreDuringCleanUp(t, name, func() {
		if _, out := postArchiveStopped(t, `{"names":["`+name+`"]}`); out.Archived != 1 {
			t.Fatalf("answer = %+v", out)
		}
	})
	if !waited {
		t.Fatal("the restore ran between the bulk archive's mark and its clean-up")
	}
	assertRestoredLast(t, name)
}

// A restore that cannot take the gate in time is refused with nothing changed, and the member can
// try again.
func TestRestoreIsRefusedWhileTheGateStaysHeld(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home := writebackEnv(t)
	prev := shelfGateWait
	shelfGateWait = 50 * time.Millisecond
	t.Cleanup(func() { shelfGateWait = prev })
	const name = "shelfbusy1"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude, Archived: true, ArchivedAt: "2026-12-01T00:00:00Z"})
	lease, err := lifegate.Enter(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	w := callHandler(HandleRestoreSession, http.MethodPost, name, "")
	if w.Code != http.StatusServiceUnavailable || errCodeOf(t, w.Body.Bytes()) != "restore_busy" {
		t.Fatalf("restore = %d %s, want 503 restore_busy", w.Code, w.Body)
	}
	if m, _ := session.ReadMeta(name); !m.Archived {
		t.Fatal("a refused restore took the session off the shelf")
	}
	lease.Release()
	if w := callHandler(HandleRestoreSession, http.MethodPost, name, ""); w.Code != http.StatusOK {
		t.Fatalf("restore once the gate is free = %d %s", w.Code, w.Body)
	}
}

// The single archive is never refused for the gate: a move that closed the session's input
// leaves the archive to go ahead without it, as before.
func TestArchiveGoesAheadWhenTheGateRefuses(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home := writebackEnv(t)
	const name = "shelfmoved1"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude, MovedTo: "elsewhere1"})
	m, _ := session.ReadMeta(name)
	if err := ArchiveSession(m); err != nil {
		t.Fatal(err)
	}
	if !archivedOnDisk(t, name) {
		t.Fatal("the archive of a moved session was not written")
	}
}

// A fresh start (?fresh=1, the answer to transcript_lost) of an archived session is refused before
// the conversation is set aside.
func TestFreshStartOfAnArchivedSessionSetsNothingAside(t *testing.T) {
	home := writebackEnv(t)
	const name = "shelffresh1"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude, Archived: true, ArchivedAt: "2026-12-01T00:00:00Z"})
	prev := startFreshFn
	t.Cleanup(func() { startFreshFn = prev })
	prepared := false
	startFreshFn = func(string) error { prepared = true; return nil }
	r := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/start?fresh=1", nil)
	r.SetPathValue("name", name)
	w := httptest.NewRecorder()
	HandleStartSession(w, r)
	if w.Code != http.StatusConflict || errCodeOf(t, w.Body.Bytes()) != errCodeSessionArchived {
		t.Fatalf("fresh start = %d %s, want 409 %s", w.Code, w.Body, errCodeSessionArchived)
	}
	if prepared {
		t.Fatal("the conversation of an archived session was set aside before the refusal")
	}
}

// An input to a stopped Managed session resumes it, except on the shelf: a scheduled send that read
// the session live just before it was archived must not start it again.
func TestManagedInputDoesNotResumeAnArchivedSession(t *testing.T) {
	home := writebackEnv(t)
	const name = "shelfinput1"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged,
		Archived: true, ArchivedAt: "2026-12-01T00:00:00Z"})
	launched := false
	useLockingDriver(t, session.KindCodex, &lockingDriver{onResume: func() { launched = true }})
	w := callHandler(HandleSessionInput, http.MethodPost, name, `{"prompt":"hello"}`)
	if w.Code != http.StatusConflict || errCodeOf(t, w.Body.Bytes()) != errCodeSessionArchived {
		t.Fatalf("input = %d %s, want 409 %s", w.Code, w.Body, errCodeSessionArchived)
	}
	if launched {
		t.Fatal("an input resumed an archived session")
	}
}

// A restore whose caller has gone away writes nothing, even when the gate is free: lifegate.Lock
// alone would take a free gate on an ended context.
func TestRestoreOnAnEndedRequestWritesNothing(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home := writebackEnv(t)
	const name = "shelfgone1"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude, Archived: true, ArchivedAt: "2026-12-01T00:00:00Z"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/restore", nil).WithContext(ctx)
	r.SetPathValue("name", name)
	w := httptest.NewRecorder()
	HandleRestoreSession(w, r)
	if w.Code != http.StatusServiceUnavailable || errCodeOf(t, w.Body.Bytes()) != "restore_busy" {
		t.Fatalf("restore = %d %s, want 503 restore_busy", w.Code, w.Body)
	}
	if m, _ := session.ReadMeta(name); !m.Archived {
		t.Fatal("a restore on an ended request took the session off the shelf")
	}
	if lifegate.WritersWaiting(name) != 0 {
		t.Fatal("the gate was left waiting")
	}
	// The gate was given back: a later restore goes through at once.
	if _, ok := RestoreSession(name); !ok {
		t.Fatal("restore after the refused one failed")
	}
}

// The working-copy restore runs under the deletion gate and the cleanup lock, so it never waits
// for the gate of a session it no longer restores, and its sessions share one short wait: past it,
// a held gate fails at once and a free one is still taken.
func TestShelvedRestoreSharesOneShortWait(t *testing.T) {
	lifegate.ResetForTest()
	t.Cleanup(lifegate.ResetForTest)
	home := writebackEnv(t)
	prevLong, prevShort := shelfGateWait, shelvedRestoreGateWait
	shelfGateWait = time.Minute
	t.Cleanup(func() { shelfGateWait, shelvedRestoreGateWait = prevLong, prevShort })
	belongs := func(m session.Meta) bool { return m.ShelfRevision == "rev1" }
	shelved := func(name string) {
		session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindClaude,
			Archived: true, ArchivedAt: "2026-12-01T00:00:00Z", ShelfRevision: "rev1"})
	}
	hold := func(name string) {
		l, err := lifegate.Enter(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Release)
	}

	// Restored by the member and starting: its start holds the gate, and the restore skips it
	// without waiting, however long the budget.
	session.WriteMeta(session.Meta{Name: "shelfskip0", Dir: home, Kind: session.KindClaude})
	hold("shelfskip0")
	shelvedRestoreGateWait = 10 * time.Second
	budget, cancel := ShelvedRestoreBudget()
	start := time.Now()
	if err := RestoreShelvedSession(budget, "shelfskip0", belongs); err != nil {
		t.Fatalf("skipped session: %v", err)
	}
	cancel()
	if time.Since(start) > 5*time.Second {
		t.Fatal("the restore waited for the gate of a session it skips")
	}

	// Six still shelved sessions whose gates stay held, then a free one.
	const budgetWait = 500 * time.Millisecond
	shelvedRestoreGateWait = budgetWait
	var held []string
	for i := range 6 {
		n := "shelfheld" + string(rune('a'+i))
		shelved(n)
		hold(n)
		held = append(held, n)
	}
	shelved("shelffree1")
	budget, cancel = ShelvedRestoreBudget()
	defer cancel()
	start = time.Now()
	for _, n := range held {
		if err := RestoreShelvedSession(budget, n, belongs); !errors.Is(err, errRestoreGate) {
			t.Fatalf("%s: err = %v, want errRestoreGate", n, err)
		}
		if !archivedOnDisk(t, n) {
			t.Fatalf("%s: a restore that could not take the gate wrote the meta", n)
		}
	}
	if took := time.Since(start); took > 4*budgetWait {
		t.Fatalf("six held sessions took %v: the wait grew with the sessions (budget %v)", took, budgetWait)
	}
	if err := RestoreShelvedSession(budget, "shelffree1", belongs); err != nil {
		t.Fatalf("free session after the budget: %v", err)
	}
	if archivedOnDisk(t, "shelffree1") {
		t.Fatal("a session with a free gate was not restored once the budget ran out")
	}
}

// A runtime a start in flight published after the archive dropped the old one leaves a live
// handle on a shelved session: an input is refused all the same, and an interrupt still reaches it.
func TestManagedInputToALiveShelvedRuntimeIsRefused(t *testing.T) {
	home := writebackEnv(t)
	const name = "shelflive1"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged,
		Archived: true, ArchivedAt: "2026-12-01T00:00:00Z"})
	prev := managedAlive
	t.Cleanup(func() { managedAlive = prev })
	managedAlive = func(session.Meta) bool { return true }
	resumed := 0
	d := &lockingDriver{onResume: func() { resumed++ }}
	m, _ := session.ReadMeta(name)
	if _, err := resumeManagedAs(d, m, true, true); !errors.Is(err, errSessionArchived) {
		t.Fatalf("input: err = %v, want errSessionArchived", err)
	}
	if resumed != 0 {
		t.Fatal("an input reached the runtime of a shelved session")
	}
	if _, err := resumeManagedAs(d, m, false, false); err != nil || resumed != 1 {
		t.Fatalf("interrupt: err = %v, resumed = %d; want it to reach the live runtime", err, resumed)
	}
}

// The shelf check on input to a live runtime does not take the meta lock, which an unrelated
// session's delete holds across tmux calls.
func TestManagedInputToALiveRuntimeDoesNotWaitForTheMetaLock(t *testing.T) {
	home := writebackEnv(t)
	const name = "shelflive2"
	session.WriteMeta(session.Meta{Name: name, Dir: home, Kind: session.KindCodex, Driver: session.DriverManaged})
	prev := managedAlive
	t.Cleanup(func() { managedAlive = prev })
	managedAlive = func(session.Meta) bool { return true }
	m, _ := session.ReadMeta(name)
	sessionLockMu.Lock()
	locked := true
	defer func() {
		if locked {
			sessionLockMu.Unlock()
		}
	}()
	done := make(chan error, 1)
	go func() {
		_, err := resumeManagedAs(&lockingDriver{}, m, true, true)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("input: %v", err)
		}
	case <-time.After(5 * time.Second):
		sessionLockMu.Unlock()
		locked = false
		<-done
		t.Fatal("an input to a live runtime waited for the meta lock")
	}
}
