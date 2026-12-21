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

// #6685: the same failed status write when no record existed (a Stop deleted it). Nothing in the
// record names the start, so the removal generation tells the retry from a real start.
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
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || !cur.OverNone || cur.OverGen == "" {
		t.Fatalf("the failed hook did not save P1's start over no record: %+v", cur)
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

// #6685: a record deleted after the failed start is a Stop that happened since, so the same
// prompt id after it is a start again, as an idle written since is.
func TestTurnStartCountedAgainAfterARecordDeletedSinceTheStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-removed-since-start"
	PersistOpen(sid, "working", "P0")
	Remove(sid)
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || !cur.OverNone {
		t.Fatalf("the failed hook did not save P1's start over no record: %+v", cur)
	}
	start := LastTurnStart(sid)
	Remove(sid) // a Stop after the failed start
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start after a deletion since the failed one was ruled out")
	}
	if st, _ := Read(sid); st.State != "working" || st.PromptID != "P1" {
		t.Fatalf("the start did not record the turn: %+v", st)
	}
}

// #6685 review: the first P1 hook wrote its record, a Stop deleted it, and the same prompt id
// comes again. The deletion must count even when the new generation cannot be written: the old
// one is dropped instead, so the start is counted and not taken for a retry.
func TestTurnStartCountedAgainAfterAStopDeletedTheStartedRecord(t *testing.T) {
	for _, tc := range []struct {
		name        string
		genWriteOut bool
	}{{"generation written", false}, {"generation write failed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			const sid = "ts-stop-after-start"
			PersistOpen(sid, "working", "P1") // saved over no record, and written
			if cur, _ := turnStarts.Read(sid); !cur.OverNone {
				t.Fatalf("the start was not saved over no record: %+v", cur)
			}
			start := LastTurnStart(sid)
			if tc.genWriteOut {
				restore := blockStaging(t, turnStarts.Dir())
				Remove(sid)
				restore()
				if _, ok := removalGens.Read(sid); ok {
					t.Fatal("a generation outlived a Remove whose new one could not be written")
				}
			} else {
				Remove(sid)
			}
			time.Sleep(5 * time.Millisecond)
			PersistOpen(sid, "working", "P1")
			if !startAfter(t, LastTurnStart(sid), start) {
				t.Fatal("a start after the Stop that deleted its record was ruled out")
			}
		})
	}
}

// #6685 review: a record that cannot be read is not "no record". Nothing may be ruled out then.
func TestTurnStartCountedAgainWhenTheRecordCannotBeRead(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-unreadable-record"
	PersistOpen(sid, "working", "P1") // saved over no record, and written
	Persist(sid, "idle")
	start := LastTurnStart(sid)
	if err := os.WriteFile(statusFiles.Path(sid), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(sid); ok || err == nil {
		t.Fatalf("the damaged record loads: ok=%v err=%v", ok, err)
	}
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start was ruled out because the record could not be read")
	}
}

// #6685 review: Remove records a deletion without rewriting the start file, so it cannot undo a
// confirmation or a completion that another writer saved while it held no lock.
func TestRemoveLeavesTheTurnStartFileAlone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-remove-keeps-file"
	PersistOpen(sid, "working", "P0")
	before, err := os.ReadFile(turnStarts.Path(sid))
	if err != nil {
		t.Fatal(err)
	}
	Remove(sid)
	after, err := os.ReadFile(turnStarts.Path(sid))
	if err != nil || string(after) != string(before) {
		t.Fatalf("Remove rewrote the start file: %q -> %q (%v)", before, after, err)
	}
}

// #6685: a record written before Rev existed has no Rev to compare. A failed write leaves it as it
// is, so the retry is told by the start having been saved over one such record.
func TestTurnStartNotCountedTwiceAfterAFailedWriteOverARecordWithNoRev(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-failed-write-norev"
	PersistOpen(sid, "working", "P0")
	write(sid, SessionStatus{State: "idle", TS: time.Now().Format(time.RFC3339)})
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if st, _ := Read(sid); st.State != "idle" || st.Rev != "" {
		t.Fatalf("the status write did not fail: %+v", st)
	}
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || !cur.OverBare {
		t.Fatalf("the failed hook did not save P1's start over a record with no Rev: %+v", cur)
	}
	start := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	PersistHeartbeat(sid, "working", "P1")
	if LastTurnStart(sid) != start {
		t.Fatal("the same prompt's retry over a record with no Rev counted as a new start")
	}
	if st, _ := Read(sid); st.State != "working" || st.PromptID != "P1" || st.Rev == "" {
		t.Fatalf("the retry did not record the turn: %+v", st)
	}
}

// #6685 review: the orphan sweep takes the removal generation with the start file, and one that
// outlived its start file (a Remove of a session that never saved a start).
func TestSweepOrphanTurnStartsTakesTheRemovalGeneration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	PersistOpen("ts-sweep-both", "working", "P0")
	Remove("ts-sweep-both")
	Persist("ts-sweep-alone", "idle")
	Remove("ts-sweep-alone")
	for _, sid := range []string{"ts-sweep-both", "ts-sweep-alone"} {
		if _, ok := removalGens.Read(sid); !ok {
			t.Fatalf("%s: Remove kept no generation", sid)
		}
	}
	if n := SweepOrphanTurnStarts(map[string]bool{}, time.Hour, time.Now()); n != 0 {
		t.Fatalf("young files swept: %d", n)
	}
	if n := SweepOrphanTurnStarts(map[string]bool{}, time.Hour, time.Now().Add(2*time.Hour)); n != 2 {
		t.Fatalf("swept %d, want 2", n)
	}
	for _, sid := range []string{"ts-sweep-both", "ts-sweep-alone"} {
		if _, ok := removalGens.Read(sid); ok {
			t.Fatalf("%s: the generation survived the sweep", sid)
		}
	}
}

// #6685 review: a start saved while the record could not be read does not claim "no record", so a
// record that is gone afterwards cannot make the same prompt a retry.
func TestTurnStartSavedOverAnUnreadableRecordRulesNothingOut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-start-over-unreadable"
	PersistOpen(sid, "working", "P0")
	if err := os.WriteFile(statusFiles.Path(sid), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	failStatusWrite(t, func() { PersistOpen(sid, "working", "P1") })
	if cur, _ := turnStarts.Read(sid); cur.PromptID != "P1" || cur.OverNone || cur.OverBare || cur.OverRev != "" {
		t.Fatalf("a start over an unreadable record names what it was saved over: %+v", cur)
	}
	if err := os.Remove(statusFiles.Path(sid)); err != nil {
		t.Fatal(err)
	}
	start := LastTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start saved over an unreadable record ruled out a later one")
	}
}

// #6685 review: when the old generation can neither be replaced nor dropped, the record stays. A
// deletion that went through would leave a start saved over no record matching the old generation.
func TestRemoveKeepsTheRecordWhenTheGenerationCannotBeChanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-remove-keeps-record"
	PersistOpen(sid, "working", "P1") // saved over no record, and written
	gen := removalGens.Path(sid)
	if err := os.Remove(gen); err != nil {
		t.Fatal(err)
	}
	// A directory that is not empty can be neither renamed over nor removed, for root as well.
	if err := os.MkdirAll(filepath.Join(gen, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	Remove(sid)
	if st, ok := Read(sid); !ok || st.State != "working" {
		t.Fatalf("the record went although its generation could not be changed: %+v", st)
	}
	if err := os.RemoveAll(gen); err != nil {
		t.Fatal(err)
	}
	Remove(sid)
	if _, ok := Read(sid); ok {
		t.Fatal("the record stayed after the generation could be changed")
	}
}

// #6685 review: a Remove stalled between changing the generation and deleting the record lets a
// start in once the lock wait is over (the lock is not exclusive past it). That start's working
// record is then deleted, and the same prompt after the Stop is a start, not a retry.
func TestTurnStartCountedAgainAfterAStalledRemove(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "ts-stalled-remove"
	old := lockWait
	lockWait = 20 * time.Millisecond
	var start string
	afterRemovalBump = func() {
		afterRemovalBump = nil
		PersistOpen(sid, "working", "P1") // waits out the lock, then writes without it
		start = LastTurnStart(sid)
	}
	defer func() { lockWait, afterRemovalBump = old, nil }()
	Remove(sid)
	if start == "" {
		t.Fatal("the start during the Remove was not saved")
	}
	if _, ok := Read(sid); ok {
		t.Fatal("the Remove left the record the stalled start wrote")
	}
	time.Sleep(5 * time.Millisecond)
	PersistOpen(sid, "working", "P1")
	if !startAfter(t, LastTurnStart(sid), start) {
		t.Fatal("a start after the Stop was ruled out by the one saved during the Remove")
	}
}

// #6685 review: a start file that is old is swept with its generation even when a Remove wrote the
// generation recently; a generation that stands alone goes by its own age.
func TestSweepOrphanTurnStartsGoesByTheStartFilesAge(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	now := time.Now()
	age := func(path string, d time.Duration) {
		t.Helper()
		if err := os.Chtimes(path, now.Add(-d), now.Add(-d)); err != nil {
			t.Fatal(err)
		}
	}
	PersistOpen("ts-aged-json", "working", "P0")
	Remove("ts-aged-json") // the generation is young
	age(turnStarts.Path("ts-aged-json"), 3*time.Hour)
	Persist("ts-young-gen", "idle")
	Remove("ts-young-gen") // a generation alone, young
	PersistOpen("ts-old-gen", "working", "P0")
	Remove("ts-old-gen")
	turnStarts.Remove("ts-old-gen")
	age(removalGens.Path("ts-old-gen"), 3*time.Hour)
	if n := SweepOrphanTurnStarts(map[string]bool{}, time.Hour, now); n != 2 {
		t.Fatalf("swept %d, want 2", n)
	}
	if _, ok := removalGens.Read("ts-aged-json"); ok {
		t.Fatal("the old start file's generation survived")
	}
	if _, ok := removalGens.Read("ts-old-gen"); ok {
		t.Fatal("the old generation survived")
	}
	if _, ok := removalGens.Read("ts-young-gen"); !ok {
		t.Fatal("a young generation was swept")
	}
}
