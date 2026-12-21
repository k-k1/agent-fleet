package status

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

// startAfter reports whether turn start a (RFC 3339 with a fraction of varying length) is later
// than b; a string comparison is not, "…05Z" sorts after "…05.005Z".
func startAfter(t *testing.T, a, b string) bool {
	t.Helper()
	ta, err := time.Parse(time.RFC3339Nano, a)
	if err != nil {
		t.Fatalf("turn start %q: %v", a, err)
	}
	tb, err := time.Parse(time.RFC3339Nano, b)
	if err != nil {
		t.Fatalf("turn start %q: %v", b, err)
	}
	return ta.After(tb)
}

// A queue run's hand-back is dropped when a turn of its tree started after the call, so the
// latest start must move on a new turn only, and must survive the stop that deletes the record.
func TestLastTurnStartMovesOnANewTurnOnly(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-turns"
	if got := LastTurnStart(sid); got != "" {
		t.Fatalf("a session with no turn has a start: %q", got)
	}
	Persist(sid, "working")
	first := LastTurnStart(sid)
	if first == "" {
		t.Fatal("the first working write recorded no start")
	}
	time.Sleep(5 * time.Millisecond)
	Persist(sid, "working") // a heartbeat
	Persist(sid, "question")
	Persist(sid, "working") // the answer, the same turn
	if got := LastTurnStart(sid); got != first {
		t.Fatalf("the same turn moved the start: %q -> %q", first, got)
	}
	PersistTurnEnd(sid, "idle")
	Remove(sid) // a stop deletes the status record
	if got := LastTurnStart(sid); got != first {
		t.Fatalf("a stop lost the start: %q", got)
	}
	time.Sleep(5 * time.Millisecond)
	Persist(sid, "working") // the next turn, after a resume
	second := LastTurnStart(sid)
	if second == first || second < first {
		t.Fatalf("a new turn did not move the start: %q -> %q", first, second)
	}
}

func TestSweepOrphanTurnStartsKeepsLiveAndYoung(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	Persist("ts-live", "working")
	Persist("ts-orphan", "working")
	if n := SweepOrphanTurnStarts(map[string]bool{"ts-live": true}, time.Hour, time.Now()); n != 0 {
		t.Fatalf("a young orphan was swept: %d", n)
	}
	if n := SweepOrphanTurnStarts(map[string]bool{"ts-live": true}, time.Hour, time.Now().Add(2*time.Hour)); n != 1 {
		t.Fatalf("swept %d, want the old orphan only", n)
	}
	if LastTurnStart("ts-live") == "" || LastTurnStart("ts-orphan") != "" {
		t.Fatal("the sweep removed the wrong start")
	}
}

// Review round 1: a working write under another prompt id is a new turn even when the end of the
// turn before was never written, and a driver's second mark of the same input is not.
func TestLastTurnStartPromptChangeAndRepeatedMark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-prompt"
	PersistOpen(sid, "working", "P1")
	first := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1") // a heartbeat of the same prompt
	if LastTurnStart(sid) != first {
		t.Fatal("a heartbeat moved the start")
	}
	PersistOpen(sid, "working", "P2") // the Stop of P1 was missed
	second := LastTurnStart(sid)
	if second == first {
		t.Fatal("a new prompt id did not move the start")
	}
	time.Sleep(5 * time.Millisecond)
	PersistTurnEnd(sid, "idle")
	PersistTurnStart(sid, "input-1")
	third := LastTurnStart(sid)
	if third == second {
		t.Fatal("a driver's start did not move the start")
	}
	time.Sleep(5 * time.Millisecond)
	PersistTurnStart(sid, "input-1") // the same input marked again on the CLI's own start
	if LastTurnStart(sid) != third {
		t.Fatal("a second mark of the same input moved the start")
	}
	RemoveTurnStart(sid)
	if LastTurnStart(sid) != "" {
		t.Fatal("not removed")
	}
}

func TestConfirmedTurnStartSurvivesAnOptimisticWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-confirmed"
	PersistRev(sid, "working")
	optimistic := LastTurnStart(sid)
	PersistHeartbeat(sid, "working", "")
	if optimistic == "" || LastConfirmedTurnStart(sid) != "" {
		t.Fatal("the optimistic working write or heartbeat counted as a confirmed start")
	}
	PersistOpen(sid, "working", "prompt")
	confirmed := LastConfirmedTurnStart(sid)
	if confirmed == "" || LastTurnStart(sid) != optimistic {
		t.Fatal("the hook should confirm the turn without restamping the optimistic start")
	}
	PersistTurnStarting(sid, "second")
	ConfirmTurnStart(sid, "first")
	if LastConfirmedTurnStart(sid) != confirmed {
		t.Fatal("an optimistic start or late acknowledgement replaced the confirmed start")
	}
	ConfirmTurnStart(sid, "second")
	Remove(sid)
	if got := LastConfirmedTurnStart(sid); got == "" || got == confirmed {
		t.Fatal("confirmation of the second turn was lost")
	}
}

func TestLegacyTurnStartIsUnconfirmed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-legacy"
	at := time.Now().Format(time.RFC3339Nano)
	if err := turnStarts.Write(sid, TurnStart{At: at, StartKey: "old"}); err != nil {
		t.Fatal(err)
	}
	if LastTurnStart(sid) != at || LastConfirmedTurnStart(sid) != "" || LastCompletedTurnStart(sid) != "" {
		t.Fatal("a legacy start should retain its timestamp without supplying confirmation or completion")
	}
}

// #6452: a turn interrupted without a Stop leaves its working behind, and the sender's optimistic
// working names no prompt. It keeps the open turn's, so the next prompt's id is still told apart
// from it, and a hook of the open turn under its own id is still the same turn.
func TestTurnStartComparesWithTheOpenTurnsPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-open-prompt"
	PersistRev(sid, "working") // optimistic, before the hook
	first := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "T1") // the hook names the turn
	if LastTurnStart(sid) != first {
		t.Fatal("the hook of the optimistic turn moved the start")
	}
	PersistRev(sid, "working") // the next send's optimistic write, over the working Esc left
	PersistOpen(sid, "working", "T1")
	if LastTurnStart(sid) != first {
		t.Fatal("a hook of the open turn, after an optimistic write, moved the start")
	}
	PersistRev(sid, "working")
	PersistOpen(sid, "working", "T2")
	if LastTurnStart(sid) == first {
		t.Fatal("a new prompt after an optimistic write over a stale working recorded no start")
	}
}

// #6452: a write inside a running turn that names no prompt keeps the turn's; an idle, an end and
// a driver's own start do not, and nothing is carried out of an idle.
func TestWriteInsideATurnKeepsItsPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-keep-prompt"
	prompt := func() string { st, _ := Read(sid); return st.PromptID }
	PersistOpen(sid, "working", "P1")
	start := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	Persist(sid, "permission")
	if prompt() != "P1" {
		t.Fatalf("a dialog dropped the turn's prompt: %q", prompt())
	}
	PersistHeartbeat(sid, "working", "P1") // the answer, the same turn
	if LastTurnStart(sid) != start {
		t.Fatal("the answer to a dialog moved the start")
	}
	Persist(sid, "idle")
	if prompt() != "" {
		t.Fatalf("an idle kept the prompt: %q", prompt())
	}
	PersistOpen(sid, "working", "P1")
	PersistTurnEnd(sid, "idle")
	if prompt() != "" {
		t.Fatalf("an end with no id took the turn's: %q", prompt())
	}
	PersistTurnEndFor(sid, "idle", "", "P1")
	PersistRev(sid, "working")
	if prompt() != "" {
		t.Fatalf("a working after an idle took the ended turn's prompt: %q", prompt())
	}
	PersistOpen(sid, "working", "P2")
	PersistTurnStart(sid, "input-1")
	if prompt() != "" {
		t.Fatalf("a driver's start took the earlier turn's prompt: %q", prompt())
	}
}

// #6452 review round 2: a prompt hook whose turn start was saved but whose status write failed
// leaves the record naming the turn before. A later hook of the same prompt is not a second start.
func TestTurnStartNotCountedTwiceAfterAFailedStatusWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-failed-write"
	PersistOpen(sid, "working", "P0")
	p0 := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if st, _ := Read(sid); st.PromptID != "P0" {
		t.Fatalf("the status write did not fail: %+v", st)
	}
	start := LastTurnStart(sid)
	if !startAfter(t, start, p0) {
		t.Fatalf("the first P1 hook saved no new start: P0 %q, now %q", p0, start)
	}
	time.Sleep(5 * time.Millisecond)
	PersistHeartbeat(sid, "working", "P1")
	if LastTurnStart(sid) != start {
		t.Fatal("the same prompt's later hook counted as a new start")
	}
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P2")
	if LastTurnStart(sid) == start {
		t.Fatal("the next prompt recorded no start")
	}
}

// blockStaging makes the writes of the store at dir fail by putting a regular file where its staging
// directory goes. Unlike a read-only directory it also fails for root, and it leaves the other
// operations on the directory (unlink, read) alone. The returned func puts the directory back.
func blockStaging(t *testing.T, dir string) func() {
	t.Helper()
	staging := filepath.Join(dir, fstore.StagingSubdir)
	if err := os.RemoveAll(staging); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staging, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(staging); err != nil {
			t.Fatal(err)
		}
	}
}

// failStatusWrite runs f with the status write failing while the turn-start file (another
// directory) is still written.
func failStatusWrite(t *testing.T, f func()) {
	t.Helper()
	defer blockStaging(t, statusFiles.Dir())()
	f()
}

// #6665: the same failed status write, started from a plain idle (a prompt sent straight from the
// Terminal). The record stays idle, and the same prompt's next hook is not a second start.
func TestTurnStartNotCountedTwiceAfterAFailedWriteFromIdle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-failed-write-idle"
	PersistOpen(sid, "working", "P0")
	p0 := LastTurnStart(sid)
	idleRev := PersistRev(sid, "idle")
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if st, _ := Read(sid); st.State != "idle" || st.Rev != idleRev {
		t.Fatalf("the status write did not fail: %+v", st)
	}
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || cur.OverRev != idleRev {
		t.Fatalf("the failed hook did not save P1's start over the idle: %+v", cur)
	}
	start := LastTurnStart(sid)
	if !startAfter(t, start, p0) {
		t.Fatalf("the first P1 hook saved no new start: P0 %q, now %q", p0, start)
	}
	time.Sleep(5 * time.Millisecond)
	PersistHeartbeat(sid, "working", "P1")
	if LastTurnStart(sid) != start {
		t.Fatal("the same prompt's retry from an idle counted as a new start")
	}
	if st, _ := Read(sid); st.State != "working" || st.PromptID != "P1" {
		t.Fatalf("the retry did not record the turn: %+v", st)
	}
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P2")
	if LastTurnStart(sid) == start {
		t.Fatal("the next prompt recorded no start")
	}
}

// #6665: an idle that a Stop or a reset really wrote after the start is not a retry. The record
// has a new Rev, so the same prompt id after it is a start again.
func TestTurnStartCountedAgainAfterAnIdleWrittenSinceTheStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-idle-since-start"
	PersistOpen(sid, "working", "P0")
	idleRev := PersistRev(sid, "idle")
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if st, _ := Read(sid); st.State != "idle" || st.Rev != idleRev {
		t.Fatalf("the status write did not fail: %+v", st)
	}
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || cur.OverRev != idleRev {
		t.Fatalf("the failed hook did not save P1's start over the idle: %+v", cur)
	}
	start := LastTurnStart(sid)
	Persist(sid, "idle") // a reset that did write
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start after an idle written since the failed one was ruled out")
	}
}

// #6665 review: the retry of a start whose status write failed is not a second start, but the
// hook that confirms the turn still confirms it (a heartbeat saved the start, a later prompt hook
// of the same id carries the confirmation).
func TestRetriedStartStillConfirmsTheTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-retry-confirms"
	PersistOpen(sid, "working", "P0")
	idleRev := PersistRev(sid, "idle")
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistHeartbeat(sid, "working", "P1") })
	if st, _ := Read(sid); st.State != "idle" || st.Rev != idleRev {
		t.Fatalf("the status write did not fail: %+v", st)
	}
	start := LastTurnStart(sid)
	confirmed := LastConfirmedTurnStart(sid)
	if confirmed == start {
		t.Fatalf("an unconfirmed heartbeat start is already confirmed: %q", confirmed)
	}
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if LastTurnStart(sid) != start {
		t.Fatal("the confirming retry counted as a new start")
	}
	if LastConfirmedTurnStart(sid) == "" || LastConfirmedTurnStart(sid) == confirmed {
		t.Fatalf("the confirming retry did not confirm the turn: %q", LastConfirmedTurnStart(sid))
	}
	if st, _ := Read(sid); st.State != "working" || st.PromptID != "P1" {
		t.Fatalf("the retry did not record the turn: %+v", st)
	}
}

// #6685: the same failed status write when no record existed (a Stop deleted it). There is no Rev
// to compare, so the retry is told by the absence still being the one the start was saved over.
func TestTurnStartNotCountedTwiceAfterAFailedWriteWithNoRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-failed-write-norecord"
	PersistOpen(sid, "working", "P0")
	p0 := LastTurnStart(sid)
	Remove(sid)
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if _, ok := Read(sid); ok {
		t.Fatal("the status write did not fail")
	}
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || cur.OverAbsence == "" {
		t.Fatalf("the failed hook did not save P1's start over the absence: %+v", cur)
	}
	start := LastTurnStart(sid)
	if !startAfter(t, start, p0) {
		t.Fatalf("the first P1 hook saved no new start: P0 %q, now %q", p0, start)
	}
	time.Sleep(5 * time.Millisecond)
	PersistHeartbeat(sid, "working", "P1")
	if LastTurnStart(sid) != start {
		t.Fatal("the same prompt's retry with no record counted as a new start")
	}
	if st, _ := Read(sid); st.State != "working" || st.PromptID != "P1" || st.Rev == "" {
		t.Fatalf("the retry did not record the turn: %+v", st)
	}
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P2")
	if LastTurnStart(sid) == start {
		t.Fatal("the next prompt recorded no start")
	}
}

// #6685: once the start's record was written, a Stop that deletes it makes the same prompt id a
// start again, whether the first write failed (and a retry wrote it) or went through.
func TestTurnStartCountedAgainAfterAStopDeletedTheWrittenRecord(t *testing.T) {
	for _, failFirst := range []bool{false, true} {
		name := "first write ok"
		if failFirst {
			name = "first write failed"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			const sid = "ts-stop-after-written"
			if failFirst {
				failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
				if _, ok := Read(sid); ok {
					t.Fatal("the status write did not fail")
				}
				time.Sleep(5 * time.Millisecond)
			}
			PersistOpen(sid, "working", "P1") // the write that goes through
			if st, _ := Read(sid); st.State != "working" {
				t.Fatalf("the record was not written: %+v", st)
			}
			start := LastTurnStart(sid)
			Remove(sid)
			time.Sleep(5 * time.Millisecond)
			PersistOpen(sid, "working", "P1")
			if !startAfter(t, LastTurnStart(sid), start) {
				t.Fatal("a start after the Stop that deleted its record was ruled out")
			}
		})
	}
}

// #6685: a status write that went through after the failed start (an idle here) settles it, so the
// same prompt id after that idle is a start again.
func TestTurnStartCountedAgainAfterAWriteSinceTheFailedStartOverNoRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-write-since-norecord"
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if _, ok := Read(sid); ok {
		t.Fatal("the status write did not fail")
	}
	start := LastTurnStart(sid)
	Persist(sid, "idle") // a reset that did write
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start after an idle written since the failed one was ruled out")
	}
}

// #6685: a record written before Rev existed has no Rev to compare. A failed write leaves it as it
// is, so the retry is told by the record's own TS.
func TestTurnStartNotCountedTwiceAfterAFailedWriteOverARecordWithNoRev(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-failed-write-norev"
	PersistOpen(sid, "working", "P0")
	p0 := LastTurnStart(sid)
	write(sid, SessionStatus{State: "idle", TS: time.Now().Format(time.RFC3339)})
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if st, _ := Read(sid); st.State != "idle" || st.Rev != "" {
		t.Fatalf("the status write did not fail: %+v", st)
	}
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || cur.OverTS == "" {
		t.Fatalf("the failed hook did not save P1's start over the record's TS: %+v", cur)
	}
	start := LastTurnStart(sid)
	if !startAfter(t, start, p0) {
		t.Fatalf("the first P1 hook saved no new start: P0 %q, now %q", p0, start)
	}
	time.Sleep(5 * time.Millisecond)
	PersistHeartbeat(sid, "working", "P1")
	if LastTurnStart(sid) != start {
		t.Fatal("the same prompt's retry over a record with no Rev counted as a new start")
	}
	if st, _ := Read(sid); st.State != "working" || st.PromptID != "P1" || st.Rev == "" {
		t.Fatalf("the retry did not record the turn: %+v", st)
	}
}

// #6685: a start file that names no absence (an older Agent's) rules nothing out over no record,
// whether the absence has an id by then or not.
func TestTurnStartNamingNoAbsenceRulesNothingOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-legacy-start-file"
	if err := turnStarts.Write(sid, TurnStart{At: time.Now().Format(time.RFC3339Nano), PromptID: "P1"}); err != nil {
		t.Fatal(err)
	}
	start := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start file that names no absence ruled a start out")
	}
	Remove(sid)
	if err := turnStarts.Write(sid, TurnStart{At: start, PromptID: "P1"}); err != nil {
		t.Fatal(err)
	}
	if nameAbsence(sid) == "" {
		t.Fatal("the absence got no id")
	}
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start file that names no absence ruled a start out over a named one")
	}
}

// #6665: a start file an older Agent wrote still says its start was saved over a Rev,
// and a record that still has it is a retry (the file survives an upgrade of the Agent).
func TestTurnStartFileWithOnlyOverRevStillRecognisesARetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-legacy-overrev"
	PersistOpen(sid, "working", "P0")
	idleRev := PersistRev(sid, "idle")
	if err := turnStarts.Write(sid, TurnStart{At: time.Now().Format(time.RFC3339Nano), PromptID: "P1", OverRev: idleRev}); err != nil {
		t.Fatal(err)
	}
	start := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	PersistHeartbeat(sid, "working", "P1")
	if LastTurnStart(sid) != start {
		t.Fatal("the retry of a start an older Agent saved counted as a new start")
	}
}

// #6685 review: a status write that went through leaves the start file alone, so the common path
// writes it once and cannot undo a confirmation or a completion another writer saved meanwhile.
func TestSuccessfulStatusWritesLeaveTheTurnStartFileAlone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-write-leaves-file"
	PersistOpen(sid, "working", "P0")
	before, err := os.ReadFile(turnStarts.Path(sid))
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(turnStarts.Path(sid))
	time.Sleep(20 * time.Millisecond)
	PersistHeartbeat(sid, "working", "P0") // the same turn: no new start
	Persist(sid, "idle")
	Remove(sid)
	after, err := os.ReadFile(turnStarts.Path(sid))
	if err != nil || string(after) != string(before) {
		t.Fatalf("a status write rewrote the start file: %q -> %q (%v)", before, after, err)
	}
	if now, _ := os.Stat(turnStarts.Path(sid)); !now.ModTime().Equal(info.ModTime()) {
		t.Fatal("a status write touched the start file")
	}
}

// #6685 review round 5: a record that existed when the failed start was saved, and that a Stop
// then deleted for real, makes the same prompt id a start again, with a Rev or without one.
func TestTurnStartCountedAgainAfterAStopDeletedTheRecordItWasSavedOver(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(sid string)
	}{
		{"idle with a Rev", func(sid string) { Persist(sid, "idle") }},
		{"idle with no Rev", func(sid string) {
			write(sid, SessionStatus{State: "idle", TS: time.Now().Format(time.RFC3339)})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			const sid = "ts-stop-deleted-existing"
			PersistOpen(sid, "working", "P0")
			tc.setup(sid)
			time.Sleep(5 * time.Millisecond)
			failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
			if st, _ := Read(sid); st.State != "idle" {
				t.Fatalf("the status write did not fail: %+v", st)
			}
			start := LastTurnStart(sid)
			Remove(sid) // a Stop that deletes the record that was there
			if _, ok := Read(sid); ok {
				t.Fatal("Remove left the record")
			}
			time.Sleep(5 * time.Millisecond)
			PersistOpen(sid, "working", "P1")
			if !startAfter(t, LastTurnStart(sid), start) {
				t.Fatal("a start after a Stop that deleted the record it was saved over was ruled out")
			}
		})
	}
}

// #6714: the start is saved in one write, before the outcome of the status write is known. A hook
// that gets no further (a full disk, a kill) needs nothing more on disk for its retry to be told.
func TestARetryIsToldFromTheOneWriteThatSavedTheStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(sid string)
	}{
		{"no record", func(string) {}},
		{"idle with a Rev", func(sid string) { Persist(sid, "idle") }},
		{"idle with no Rev", func(sid string) { write(sid, SessionStatus{State: "idle", TS: "2026-12-21T00:00:00Z"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			const sid = "ts-one-write"
			tc.setup(sid)
			unlock, ok := lockSid(sid)
			if !ok {
				t.Fatal("lock")
			}
			noteTurnStart(sid, SessionStatus{State: "working", PromptID: "P1", startConfirmed: true})
			unlock()
			start := LastTurnStart(sid)
			if start == "" {
				t.Fatal("the start was not saved")
			}
			before, err := os.Stat(turnStarts.Path(sid))
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(5 * time.Millisecond)
			failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") }) // a retry that fails as well
			PersistOpen(sid, "working", "P1")
			if LastTurnStart(sid) != start {
				t.Fatal("the retry counted as a new start")
			}
			after, err := os.Stat(turnStarts.Path(sid))
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("the start file was written again (%v)", err)
			}
		})
	}
}

// #6714: a Stop after the failed start that finds no record to delete still ends the absence, so
// the same prompt id is a start again. The same holds for a Stop that could not take the lock.
func TestTurnStartCountedAgainAfterAStopThatFoundNoRecord(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "lock free", true: "lock held"}[held], func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			defer func(d time.Duration) { lockWait = d }(lockWait)
			const sid = "ts-stop-no-record"
			failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
			if _, ok := Read(sid); ok {
				t.Fatal("the status write did not fail")
			}
			start := LastTurnStart(sid)
			if held {
				lockWait = 20 * time.Millisecond
				unlock, ok := lockSid(sid)
				if !ok {
					t.Fatal("lock")
				}
				Remove(sid)
				unlock()
			} else {
				Remove(sid)
			}
			time.Sleep(5 * time.Millisecond)
			PersistOpen(sid, "working", "P1")
			if !startAfter(t, LastTurnStart(sid), start) {
				t.Fatal("a start after a Stop that found no record was ruled out")
			}
		})
	}
}

// #6714: an older Agent's Remove knows no absence id. It unlinks the lock file with the record,
// which takes the id along, so a start this Agent saved over no record is not matched after it.
func TestAnOlderAgentsRemoveEndsTheAbsence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-older-remove"
	PersistOpen(sid, "working", "P1")
	if cur, _ := turnStarts.Read(sid); cur.OverAbsence == "" {
		t.Fatalf("the start was not saved over the absence: %+v", cur)
	}
	start := LastTurnStart(sid)
	for _, p := range []string{statusFiles.Path(sid), lockPath(sid)} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start after an older Agent's Remove was ruled out")
	}
}

// #6714: a Remove cut off once the record is gone leaves the lock file. The id is gone by then.
func TestARemoveCutOffAfterTheRecordLeavesNoAbsenceID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	defer func(d time.Duration) { lockWait = d }(lockWait)
	const sid = "ts-remove-cut-off"
	PersistOpen(sid, "working", "P1")
	if absenceID(sid) == "" {
		t.Fatal("the absence got no id")
	}
	unlock, ok := lockSid(sid) // held, so that Remove leaves the lock file as a cut-off one would
	if !ok {
		t.Fatal("lock")
	}
	lockWait = 20 * time.Millisecond
	Remove(sid)
	unlock()
	if _, err := os.Stat(lockPath(sid)); err != nil {
		t.Fatal(err)
	}
	if id := absenceID(sid); id != "" {
		t.Fatalf("the absence kept its id: %q", id)
	}
}

// #6714: a record that cannot be read is not an absent one. A start saved over it, or a retry that
// meets it, rules nothing out. A directory in the record's place fails the read for root as well.
func TestAnUnreadableRecordRulesNothingOut(t *testing.T) {
	block := func(t *testing.T, sid string) {
		t.Helper()
		if err := os.MkdirAll(statusFiles.Path(sid), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(sid); err == nil {
			t.Fatal("the record can still be read")
		}
	}
	for _, atSave := range []bool{true, false} {
		t.Run(map[bool]string{true: "at save", false: "at retry"}[atSave], func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			const sid = "ts-unreadable"
			if atSave {
				block(t, sid)
			}
			failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
			cur, _ := turnStarts.Read(sid)
			if cur.PromptID != "P1" || (cur.OverAbsence == "") != atSave || cur.OverRev != "" || cur.OverTS != "" {
				t.Fatalf("the start names the wrong state: %+v", cur)
			}
			if atSave {
				if err := os.Remove(statusFiles.Path(sid)); err != nil {
					t.Fatal(err)
				}
			} else {
				block(t, sid)
			}
			time.Sleep(5 * time.Millisecond)
			PersistOpen(sid, "working", "P1")
			if !startAfter(t, LastTurnStart(sid), cur.At) {
				t.Fatal("a start was ruled out by a record that could not be read")
			}
		})
	}
}
