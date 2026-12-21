package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// ledgerFixture is an isolated home with one session's leftovers of each kind a purge drops:
// a codex message ledger, or an agy conversation's recorded command steps.
func ledgerFixture(t *testing.T, name, kind string) (m session.Meta, leftover string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(home, "sessions"))
	m = session.Meta{Name: name, Dir: home, Kind: kind}
	leftover = filepath.Join(paths.AgentStateDir(), "codex-msgledger", name+".json")
	if kind == session.KindAgy {
		const conv = "00010203-0405-4607-8809-0a0b0c0d0e0f"
		agents.NewSidStore("agy-sid").Write(session.UUID(m.Dir, m.Name), conv)
		leftover = filepath.Join(paths.AgentStateDir(), "agy-command-steps", conv, "4.txt")
	} else if kind == session.KindPi {
		leftover = filepath.Join(paths.AgentStateDir(), "pi-msgledger", name+".json")
	}
	if err := os.MkdirAll(filepath.Dir(leftover), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(leftover, []byte(`["m1"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	return m, leftover
}

func TestPiCancellationMarkerSurvivesUntilTheLastTrashArchiveIsPurged(t *testing.T) {
	m, ledgerPath := ledgerFixture(t, "pitrash01", session.KindPi)
	m.Driver = session.DriverManaged
	staging := filepath.Join(filepath.Dir(ledgerPath), fstore.StagingSubdir)
	if err := os.WriteFile(staging, nil, 0600); err != nil {
		t.Fatal(err)
	}
	q := agents.NewTurnQueue(m.Name, agents.NewMsgLedger("pi-msgledger"), agents.LedgerAtTake)
	q.PersistAllInputs()
	id, _ := q.Accept(agents.TurnInput{
		ClientMessageID: "cm_cancelled", Prompt: "discard this", Origin: agents.Origin{Kind: agents.OriginMember},
	})
	if _, err := q.Remove(id); !errors.Is(err, agents.ErrQueueStorage) {
		t.Fatalf("fixture could not interrupt cancellation cleanup: %v", err)
	}
	first, last := writeSessionArchive(t, m, 0), writeSessionArchive(t, m, 1)
	sessionx.ForgetRuntime(m)
	agents.SweepHeld()
	if items := agents.DurableQueueItems(m.Name); len(items) != 1 || items[0].State != agents.EntryCancelPending {
		t.Fatalf("moving to the trash or boot cleanup lost the marker: %+v", items)
	}
	if _, err := purgeCleanupArchive(first.ID); err != nil {
		t.Fatal(err)
	}
	dropPurgedLedgers([]cleanupManifest{first})
	if !agents.HeldWaiting(m.Name, id) {
		t.Fatal("a surviving trash archive lost the cancellation marker")
	}
	if _, err := purgeCleanupArchive(last.ID); err != nil {
		t.Fatal(err)
	}
	dropPurgedLedgers([]cleanupManifest{last})
	if agents.HeldWaiting(m.Name, id) {
		t.Fatal("permanent purge left the cancellation marker")
	}
}

func writeSessionArchive(t *testing.T, m session.Meta, sec int) cleanupManifest {
	t.Helper()
	at := time.Date(2026, 8, 1, 0, 0, sec, 0, time.UTC)
	man := cleanupManifest{ID: newCleanupID(at, m.Name), At: at.Format(time.RFC3339), Reason: "delete_session",
		Sessions: []cleanupArchivedSession{{Name: m.Name, Kind: m.Kind, Meta: marshalMeta(m)}}}
	if err := writeCleanupArchive(&man, nil); err != nil {
		t.Fatal(err)
	}
	return man
}

func onDisk(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Stat(p)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return err == nil
}

// A restored session deleted again while its old archive is purged: the delete must not land
// between the listing of the remaining archives and the read of the meta, where neither shows
// the session and its ledger would go although the new archive can be restored.
func TestPurgeKeepsTheLedgerOfASessionDeletedAgainMeanwhile(t *testing.T) {
	for _, kind := range []string{session.KindCodex, session.KindAgy} {
		t.Run(kind, func(t *testing.T) {
			m, leftover := ledgerFixture(t, "redel01", kind)
			man := writeSessionArchive(t, m, 0)
			session.WriteMeta(m) // restored since
			if _, err := purgeCleanupArchive(man.ID); err != nil {
				t.Fatal(err)
			}
			trash := func() {
				if _, _, err := trashSession(m, false); err != nil {
					t.Errorf("delete again: %v", err)
				}
			}
			ran, excluded := false, false
			ledgerDropAfterList = func() {
				ran = true
				l := sessionTrashLock(m.Name)
				if !l.TryLock() {
					excluded = true
					return
				}
				l.Unlock()
				trash()
			}
			t.Cleanup(func() { ledgerDropAfterList = nil })

			dropPurgedLedgers([]cleanupManifest{man})
			if !ran {
				t.Fatal("the seam between the two checks never ran")
			}
			if !excluded {
				t.Error("a delete of the same session could run between the two checks")
			} else {
				trash() // the delete that waited; a lock left held would hang here
			}
			if !trashHolds(t, m.Name) {
				t.Fatal("the second delete left no archive")
			}
			if !onDisk(t, leftover) {
				t.Fatal("the purge dropped what the session's new archive still needs")
			}
		})
	}
}

// A purge that finds a name taken waits and then decides, rather than skipping: the holder can be
// a restore that fails because this very purge won, and nothing else would drop the ledger. The
// other sessions of the batch stay free meanwhile, or restoring one of them would answer 409 for
// as long as an unrelated session is being restored.
func TestPurgeWaitsForABusyNameWithoutHoldingTheOthers(t *testing.T) {
	busy, leftover := ledgerFixture(t, "wait002", session.KindCodex)
	other := session.Meta{Name: "wait001", Dir: busy.Dir, Kind: session.KindCodex} // taken first
	gone := []cleanupManifest{writeSessionArchive(t, other, 0), writeSessionArchive(t, busy, 1)}
	for _, man := range gone {
		if _, err := purgeCleanupArchive(man.ID); err != nil {
			t.Fatal(err)
		}
	}
	kept := writeSessionArchive(t, other, 2)

	waiting := make(chan string, 1)
	trashNameBusy = func(name string) { waiting <- name }
	t.Cleanup(func() { trashNameBusy = nil })
	unlock := lockTrashName(busy.Name)
	done := make(chan struct{})
	go func() { defer close(done); dropPurgedLedgers(gone) }()
	select {
	case name := <-waiting:
		if name != busy.Name {
			t.Errorf("waits for %s, want %s", name, busy.Name)
		}
		if _, err := restoreCleanupArchive(kept.ID); err != nil {
			t.Errorf("restore of another session of the batch: %v", err)
		}
		if !onDisk(t, leftover) {
			t.Error("the ledger went while its session was being worked on")
		}
	case <-done:
		t.Error("the purge did not wait for the holder of the name lock")
	}
	unlock()
	<-done
	if onDisk(t, leftover) {
		t.Fatal("the ledger stayed although nothing can bring the session back")
	}
}

// One purge by age can take several archives of one session; a lock taken twice would hang here.
func TestPurgeByAgeTakesTwoArchivesOfOneSession(t *testing.T) {
	m, leftover := ledgerFixture(t, "twice01", session.KindCodex)
	writeSessionArchive(t, m, 0)
	writeSessionArchive(t, m, 1)
	old := nowUTC
	nowUTC = func() time.Time { return time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowUTC = old })

	rec := httptest.NewRecorder()
	handlePurgeOldCleanupArchives(rec, httptest.NewRequest("DELETE", "/cleanup/archives?older_than_days=1", nil))
	if rec.Code != http.StatusOK || trashHolds(t, m.Name) {
		t.Fatalf("purge by age = %d %s", rec.Code, rec.Body)
	}
	if onDisk(t, leftover) {
		t.Fatal("the ledger stayed after both archives were purged")
	}
}

// What the purge finds next to the purged archive decides whether the ledger goes: anything a
// restore could still use, or that cannot be read, keeps it; only a proven absence drops it.
func TestPurgeDropsTheLedgerOnlyWhenTheSessionIsProvablyGone(t *testing.T) {
	store := func(id, ext string) string { return filepath.Join(cleanupStoreDir(), id+ext) }
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, m session.Meta)
		keep  bool
		root  bool // meaningless as root, which no file mode keeps out
	}{
		{name: "nothing left", setup: func(*testing.T, session.Meta) {}},
		{name: "sidecar missing, tarball valid", keep: true, setup: func(t *testing.T, m session.Meta) {
			must(t, os.Remove(store(writeSessionArchive(t, m, 1).ID, ".json")))
		}},
		{name: "sidecar cut short, tarball valid", keep: true, setup: func(t *testing.T, m session.Meta) {
			must(t, os.WriteFile(store(writeSessionArchive(t, m, 1).ID, ".json"), []byte(`{"id":`), 0o600))
		}},
		{name: "sidecar missing, tarball with a large manifest", keep: true, setup: func(t *testing.T, m session.Meta) {
			at := time.Date(2026, 8, 1, 0, 0, 1, 0, time.UTC)
			man := cleanupManifest{ID: newCleanupID(at, m.Name), At: at.Format(time.RFC3339),
				Reason:   strings.Repeat("x", 5<<20),
				Sessions: []cleanupArchivedSession{{Name: m.Name, Kind: m.Kind, Meta: marshalMeta(m)}}}
			must(t, writeCleanupArchive(&man, nil))
			must(t, os.Remove(store(man.ID, ".json")))
			f, err := os.Open(store(man.ID, ".tar.gz"))
			must(t, err)
			defer f.Close()
			if _, _, err := readCleanupTar(f, man.ID); err != nil {
				t.Fatalf("a restore cannot read it, so the case proves nothing: %v", err)
			}
		}},
		{name: "archive unreadable", keep: true, root: true, setup: func(t *testing.T, m session.Meta) {
			id := writeSessionArchive(t, m, 1).ID
			must(t, os.Remove(store(id, ".json")))
			must(t, os.Chmod(store(id, ".tar.gz"), 0))
		}},
		{name: "trash directory unreadable", keep: true, root: true, setup: func(t *testing.T, m session.Meta) {
			must(t, os.Chmod(cleanupStoreDir(), 0o300))
			t.Cleanup(func() { _ = os.Chmod(cleanupStoreDir(), 0o700) })
		}},
		// No restore can use it, so it must not hold every later purge's ledger either.
		{name: "archive of nothing readable", setup: func(t *testing.T, _ session.Meta) {
			must(t, os.WriteFile(store("20260801-000009-junk", ".tar.gz"), []byte("not gzip"), 0o600))
		}},
		{name: "meta present", keep: true, setup: func(_ *testing.T, m session.Meta) { session.WriteMeta(m) }},
		{name: "meta unreadable", keep: true, setup: func(t *testing.T, m session.Meta) {
			session.WriteMeta(m)
			must(t, os.WriteFile(session.MetaPath(m.Name), []byte(`{"name":`), 0o600))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.root && os.Geteuid() == 0 {
				t.Skip("root reads it anyway")
			}
			m, leftover := ledgerFixture(t, "proof01", session.KindCodex)
			man := writeSessionArchive(t, m, 0)
			if _, err := purgeCleanupArchive(man.ID); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, m)
			dropPurgedLedgers([]cleanupManifest{man})
			if got := onDisk(t, leftover); got != tc.keep {
				t.Fatalf("ledger kept = %v, want %v", got, tc.keep)
			}
		})
	}
}
