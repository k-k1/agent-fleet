package status

import (
	"os"
	"strings"
	"testing"
	"time"
)

// duringOutcome runs f once, between the read of a start and the write of its outcome, with the
// per-sid lock still held by the writer of that outcome: what a stall longer than lockWait lets in.
func duringOutcome(t *testing.T, f func()) (ran func() bool) {
	t.Helper()
	oldWait, oldSeam := lockWait, beforeOutcome
	t.Cleanup(func() { lockWait, beforeOutcome = oldWait, oldSeam })
	lockWait = 20 * time.Millisecond
	done := false
	beforeOutcome = func() {
		if done {
			return // f's own outcome
		}
		done = true
		time.Sleep(5 * time.Millisecond)
		f()
	}
	return func() bool { return done }
}

func outcomeFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(turnConfirms.Dir())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names
}

// #6737: a writer that stalls between reading a start and recording its confirmation or completion
// must not put that start back over the one a hook saved meanwhile without the lock. What it
// learnt still counts, for the start it was about.
func TestAStalledOutcomeKeepsTheNewerStart(t *testing.T) {
	const sid = "to-stalled"
	for _, tc := range []struct {
		name      string
		setup     func()
		stalled   func()
		completes bool
	}{
		{"driver confirmation", func() { PersistTurnStarting(sid, "k1") }, func() { ConfirmTurnStart(sid, "k1") }, false},
		{"repeated driver mark", func() { PersistTurnStarting(sid, "k1") }, func() { PersistTurnStart(sid, "k1") }, false},
		{"hook after the optimistic write", func() { PersistRev(sid, "working") }, func() { PersistOpen(sid, "working", "P1") }, false},
		{"completion", func() { PersistTurnStart(sid, "k1") }, func() { PersistManagedTurnCompleted(sid) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			tc.setup()
			first := LastTurnStart(sid)
			confirmed := LastConfirmedTurnStart(sid)
			var second string
			ran := duringOutcome(t, func() {
				PersistTurnStarting(sid, "k2") // not confirmed yet, so what is known is the first's
				second = LastTurnStart(sid)
			})
			tc.stalled()
			if !ran() || !startAfter(t, second, first) {
				t.Fatalf("no newer start was saved during the stall: %q -> %q", first, second)
			}
			if got := LastTurnStart(sid); got != second {
				t.Fatalf("the stalled write put back an older start: %q, want %q", got, second)
			}
			if tc.completes {
				if got := LastCompletedTurnStart(sid); got != first {
					t.Fatalf("the completion was lost: %q, want %q", got, first)
				}
			} else if got := LastConfirmedTurnStart(sid); got == "" || got == confirmed {
				t.Fatalf("the confirmation was lost: %q", got)
			}
			// The start after that carries it on in the start file.
			wantConfirmed, wantCompleted := LastConfirmedTurnStart(sid), LastCompletedTurnStart(sid)
			PersistTurnStarting(sid, "k3")
			cur, _ := turnStarts.Read(sid)
			if cur.ConfirmedAt != wantConfirmed || cur.CompletedStartAt != wantCompleted {
				t.Fatalf("the next start dropped the outcome: %+v", cur)
			}
		})
	}
}

// #6737: the newer start's own outcome, recorded during the stall, is not replaced either.
func TestAStalledOutcomeKeepsTheNewerStartsOutcome(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "to-both"
	PersistTurnStart(sid, "k1")
	var second, confirmed string
	ran := duringOutcome(t, func() {
		PersistTurnStarting(sid, "k2")
		PersistTurnStart(sid, "k2")
		PersistManagedTurnCompleted(sid)
		second, confirmed = LastTurnStart(sid), LastConfirmedTurnStart(sid)
	})
	PersistManagedTurnCompleted(sid)
	if !ran() {
		t.Fatal("nothing ran during the stall")
	}
	if LastTurnStart(sid) != second || LastConfirmedTurnStart(sid) != confirmed || LastCompletedTurnStart(sid) != second {
		t.Fatalf("the stalled completion moved the newer turn back: start %q confirmed %q completed %q, want %q %q %q",
			LastTurnStart(sid), LastConfirmedTurnStart(sid), LastCompletedTurnStart(sid), second, confirmed, second)
	}
}

// #6737: a start confirmed by the write that saved it is the latest confirmation, whatever file the
// start before it left.
func TestAStartConfirmedAtItsSaveIsTheLatestConfirmation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "to-own"
	PersistTurnStarting(sid, "k1")
	ConfirmTurnStart(sid, "k1")
	earlier := LastConfirmedTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	PersistTurnStart(sid, "k2")
	if got := LastConfirmedTurnStart(sid); got != LastTurnStart(sid) || got == earlier {
		t.Fatalf("the latest confirmation is %q, want the start's own %q", got, LastTurnStart(sid))
	}
}

// #6737: an unconfirmed start does not complete, a confirmation keeps its first time, and an
// outcome never touches the start file.
func TestOutcomesLeaveTheStartFileAlone(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "to-file"
	PersistTurnStarting(sid, "k1")
	before, err := os.ReadFile(turnStarts.Path(sid))
	if err != nil {
		t.Fatal(err)
	}
	PersistManagedTurnCompleted(sid)
	if got := LastCompletedTurnStart(sid); got != "" {
		t.Fatalf("an unconfirmed start completed: %q", got)
	}
	ConfirmTurnStart(sid, "k1")
	confirmed := LastConfirmedTurnStart(sid)
	time.Sleep(5 * time.Millisecond)
	ConfirmTurnStart(sid, "k1")
	if confirmed == "" || LastConfirmedTurnStart(sid) != confirmed {
		t.Fatalf("a repeated confirmation moved it: %q -> %q", confirmed, LastConfirmedTurnStart(sid))
	}
	PersistManagedTurnCompleted(sid)
	if got := LastCompletedTurnStart(sid); got != LastTurnStart(sid) {
		t.Fatalf("the completion was not recorded: %q", got)
	}
	if after, err := os.ReadFile(turnStarts.Path(sid)); err != nil || string(after) != string(before) {
		t.Fatalf("an outcome rewrote the start file: %q -> %q (%v)", before, after, err)
	}
}

// #6737, upgrade: the outcome an older Agent wrote into the start file still counts.
func TestOutcomeInAnOlderAgentsStartFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "to-upgrade"
	at, confirmed := "2026-12-21T00:00:00.5Z", "2026-12-21T00:00:01.5Z"
	old := TurnStart{At: at, StartKey: "k1", ConfirmedAt: confirmed, ConfirmedStartAt: at}
	if err := turnStarts.Write(sid, old); err != nil {
		t.Fatal(err)
	}
	ConfirmTurnStart(sid, "k1")
	if LastConfirmedTurnStart(sid) != confirmed || len(outcomeFiles(t)) != 0 {
		t.Fatalf("a start confirmed by the older Agent was confirmed again: %q %v", LastConfirmedTurnStart(sid), outcomeFiles(t))
	}
	PersistManagedTurnCompleted(sid) // the turn that was running over the upgrade
	if got := LastCompletedTurnStart(sid); got != at {
		t.Fatalf("the completion after the upgrade was not recorded: %q", got)
	}
}

// #6737, upgrade: a completion that stands only in the older Agent's start file is not recorded
// again, and the next start carries it on.
func TestCompletionInAnOlderAgentsStartFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "to-upgrade-completed"
	at, confirmed := "2026-12-21T00:00:00.5Z", "2026-12-21T00:00:01.5Z"
	old := TurnStart{At: at, StartKey: "k1", ConfirmedAt: confirmed, ConfirmedStartAt: at, CompletedStartAt: at}
	if err := turnStarts.Write(sid, old); err != nil {
		t.Fatal(err)
	}
	PersistManagedTurnCompleted(sid)
	if got := outcomeFiles(t); LastCompletedTurnStart(sid) != at || len(got) != 0 {
		t.Fatalf("a start completed by the older Agent was completed again: %q %v", LastCompletedTurnStart(sid), got)
	}
	PersistTurnStarting(sid, "k2")
	if LastTurnStart(sid) == at || LastConfirmedTurnStart(sid) != confirmed || LastCompletedTurnStart(sid) != at {
		t.Fatalf("the next start lost the older Agent's outcome: %q %q", LastConfirmedTurnStart(sid), LastCompletedTurnStart(sid))
	}
}

// #6737, rollback: an older Agent reads the start file alone, so each start leaves in it what was
// known by then. After the next upgrade, outcome files of starts it has replaced say nothing.
func TestOutcomeAcrossARollback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid = "to-rollback"
	PersistTurnStarting(sid, "k1")
	ConfirmTurnStart(sid, "k1")
	PersistManagedTurnCompleted(sid)
	first, confirmed := LastTurnStart(sid), LastConfirmedTurnStart(sid)
	PersistTurnStarting(sid, "k2")
	cur, _ := turnStarts.Read(sid)
	if cur.ConfirmedAt != confirmed || cur.ConfirmedStartAt != first || cur.CompletedStartAt != first {
		t.Fatalf("the start file does not carry the earlier outcome: %+v", cur)
	}
	ConfirmTurnStart(sid, "k2")
	// The older Agent then starts, confirms and completes a turn in the start file alone, without
	// the fields it does not know.
	at := time.Now().Add(time.Second).Format(time.RFC3339Nano)
	if err := turnStarts.Write(sid, TurnStart{At: at, ConfirmedAt: at, ConfirmedStartAt: at, CompletedStartAt: at}); err != nil {
		t.Fatal(err)
	}
	if LastConfirmedTurnStart(sid) != at || LastCompletedTurnStart(sid) != at {
		t.Fatalf("a replaced start's outcome hid the older Agent's: %q %q", LastConfirmedTurnStart(sid), LastCompletedTurnStart(sid))
	}
}

// #6737: outcome files do not pile up over the turns, and go with the session.
func TestOutcomeFilesAreRemoved(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid, other = "to-remove", "to-remove-other"
	turn := func(sid, key string) {
		PersistTurnStarting(sid, key)
		ConfirmTurnStart(sid, key)
		PersistManagedTurnCompleted(sid)
	}
	for _, key := range []string{"k1", "k2", "k3", "k4", "k5"} {
		turn(sid, key)
	}
	if got := outcomeFiles(t); len(got) != 4 { // the latest start's and the one's before it
		t.Fatalf("outcome files after five turns: %v", got)
	}
	turn(other, "k1")
	RemoveTurnStart(sid)
	if LastConfirmedTurnStart(sid) != "" || LastCompletedTurnStart(sid) != "" {
		t.Fatal("the outcome outlived its start")
	}
	left := outcomeFiles(t)
	if len(left) != 2 || !strings.HasPrefix(left[0], other+outcomeSep) || !strings.HasPrefix(left[1], other+outcomeSep) {
		t.Fatalf("RemoveTurnStart left %v, want the other session's two", left)
	}
}

// #6737: a confirmation that lands after its session was deleted brings no start back, and the
// sweep removes it, as it does the outcomes an older Agent's deletion left behind.
func TestOutcomeAfterADeletionIsSwept(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sid, live = "to-orphan", "to-live"
	PersistTurnStarting(live, "k1")
	ConfirmTurnStart(live, "k1")
	PersistTurnStarting(sid, "k1")
	ran := duringOutcome(t, func() { RemoveTurnStart(sid) })
	ConfirmTurnStart(sid, "k1")
	if !ran() || LastTurnStart(sid) != "" || LastConfirmedTurnStart(sid) != "" {
		t.Fatalf("a late confirmation brought the start back: %q %q", LastTurnStart(sid), LastConfirmedTurnStart(sid))
	}
	lives := map[string]bool{live: true}
	SweepOrphanTurnStarts(lives, time.Hour, time.Now())
	if got := outcomeFiles(t); len(got) != 2 {
		t.Fatalf("a young outcome was swept: %v", got)
	}
	SweepOrphanTurnStarts(lives, time.Hour, time.Now().Add(2*time.Hour))
	if got := outcomeFiles(t); len(got) != 1 || !strings.HasPrefix(got[0], live+outcomeSep) {
		t.Fatalf("the sweep left %v, want the live session's only", got)
	}
	if LastConfirmedTurnStart(live) == "" {
		t.Fatal("the sweep took a live session's confirmation")
	}
}
