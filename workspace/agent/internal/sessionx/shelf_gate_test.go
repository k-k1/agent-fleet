package sessionx

import (
	"context"
	"encoding/json"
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
		deadline := time.Now().Add(2 * time.Second)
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
