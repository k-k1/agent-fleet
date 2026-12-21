package turnchange

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"
)

func begin(t *testing.T, slot string, r *repo, thread, turn string) {
	t.Helper()
	s, err := Begin(context.Background(), slot, r.dir)
	if err != nil || s == nil {
		t.Fatalf("Begin = %v, %v", s, err)
	}
	if err := s.Bind(thread, turn); err != nil {
		t.Fatal(err)
	}
}

func finish(t *testing.T, slot, thread, turn string) {
	t.Helper()
	if err := Finish(context.Background(), slot, thread, turn); err != nil {
		t.Fatal(err)
	}
}

func turnsOf(t *testing.T, slot string) []Turn {
	t.Helper()
	turns, err := Turns(slot)
	if err != nil {
		t.Fatal(err)
	}
	return turns
}

func TestRecordsEachTurnUnderItsOwnIDs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)

	begin(t, "slot", r, "thr", "t1")
	r.write("edited.txt", "two\n")
	r.commitAll("work")
	finish(t, "slot", "thr", "other") // another turn's end
	finish(t, "slot", "elsewhere", "t1")
	if n := len(turnsOf(t, "slot")); n != 0 {
		t.Fatalf("%d turns recorded by ends that are not the open turn's", n)
	}
	finish(t, "slot", "thr", "t1")

	r.write("between.txt", "between the turns\n")
	begin(t, "slot", r, "thr", "t2")
	r.write("new.txt", "x\n")
	finish(t, "slot", "thr", "t2")
	r.write("late.txt", "after the end\n")
	finish(t, "slot", "thr", "t2") // delivered twice

	turns := turnsOf(t, "slot")
	if len(turns) != 2 || turns[0].Turn != "t1" || turns[1].Turn != "t2" {
		t.Fatalf("turns = %+v, want t1 and t2", turns)
	}
	wantChanges(t, turns[0].Comparison, "edit edited.txt")
	wantChanges(t, turns[1].Comparison, "add new.txt")
	if turns[0].Root != r.dir || turns[0].StartHead == turns[0].Head || turns[0].EndedAt.Before(turns[0].StartedAt) {
		t.Errorf("turn = %+v", turns[0])
	}
	if n := len(turnsOf(t, "other-slot")); n != 0 {
		t.Errorf("another slot has %d turns", n)
	}
}

// A turn whose end nobody saw has no known end state. Reading it when the next turn starts would
// give it the edits made in between.
func TestBeginDropsATurnThatNeverEnded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	begin(t, "slot", r, "thr", "lost")
	r.write("new.txt", "x\n")
	begin(t, "slot", r, "thr", "next")
	finish(t, "slot", "thr", "lost")
	// The same when the next turn gets no baseline of its own.
	begin(t, "slot", r, "thr", "lost")
	if _, err := Begin(context.Background(), "slot", t.TempDir()); err == nil {
		t.Fatal("a baseline outside a repository")
	}
	finish(t, "slot", "thr", "lost")
	if turns := turnsOf(t, "slot"); len(turns) != 0 {
		t.Errorf("turns = %+v, want none", turns)
	}
}

func TestFailedComparisonLeavesNoRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	begin(t, "slot", r, "thr", "t1")
	if err := os.RemoveAll(r.dir); err != nil {
		t.Fatal(err)
	}
	if err := Finish(context.Background(), "slot", "thr", "t1"); err == nil {
		t.Error("no error for a working copy that is gone")
	}
	if turns := turnsOf(t, "slot"); len(turns) != 0 {
		t.Errorf("turns = %+v, want none", turns)
	}
	if _, ok := openTurns.Read("slot"); ok {
		t.Error("the turn stayed open")
	}
}

func TestTurnsSurvivesATornAndARepeatedLine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	begin(t, "slot", r, "thr", "t1")
	finish(t, "slot", "thr", "t1")
	f, err := os.OpenFile(logPath("slot"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"thread":"thr","turn":"torn","ro`)
	_ = f.Close()
	if err := appendTurn("slot", Turn{Thread: "thr", Turn: "t1", Root: "again"}); err != nil {
		t.Fatal(err)
	}
	begin(t, "slot", r, "thr", "t2")
	finish(t, "slot", "thr", "t2")
	turns := turnsOf(t, "slot")
	if len(turns) != 2 || turns[0].Turn != "t1" || turns[0].Root != r.dir || turns[1].Turn != "t2" {
		t.Errorf("turns = %+v, want the first t1, then t2", turns)
	}
}

func TestOversizedWorkingCopyIsPaused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	for i := range maxDirty + 1 {
		r.write(fmt.Sprintf("many/%d", i), "")
	}
	if _, err := Begin(context.Background(), "large", r.dir); !errors.Is(err, ErrTooManyChanges) {
		t.Fatalf("err = %v, want ErrTooManyChanges", err)
	}
	if s, err := Begin(context.Background(), "large", r.dir); s != nil || err != nil {
		t.Errorf("Begin = %v, %v; want nothing while paused", s, err)
	}
}

// A record that cannot be written is lost. Keeping the turn open instead would let a later call
// compare with whatever the working copy holds by then.
func TestUnwritableRecordClosesTheTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	begin(t, "slot", r, "thr", "t1")
	if err := os.Mkdir(logPath("slot"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Finish(context.Background(), "slot", "thr", "t1"); err == nil {
		t.Error("no error for a record that was not written")
	}
	if _, ok := openTurns.Read("slot"); ok {
		t.Error("the turn stayed open")
	}
}

func TestSlowWorkingCopyIsPaused(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := Begin(ctx, "slow", r.dir); err == nil {
		t.Fatal("no error past the deadline")
	}
	if s, err := Begin(context.Background(), "slow", r.dir); s != nil || err != nil {
		t.Errorf("Begin = %v, %v; want nothing while paused", s, err)
	}
	if err := Remove("slow"); err != nil {
		t.Fatal(err)
	}
	if s, err := Begin(context.Background(), "slow", r.dir); s == nil || err != nil {
		t.Errorf("Begin = %v, %v; want a baseline once the slot is gone", s, err)
	}
}

func TestRemove(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	begin(t, "slot", r, "thr", "t1")
	finish(t, "slot", "thr", "t1")
	begin(t, "slot", r, "thr", "t2")
	if err := Remove("slot"); err != nil {
		t.Fatal(err)
	}
	finish(t, "slot", "thr", "t2")
	if turns := turnsOf(t, "slot"); len(turns) != 0 {
		t.Errorf("turns = %+v after Remove", turns)
	}
	if err := Remove("slot"); err != nil {
		t.Errorf("second Remove: %v", err)
	}
}

// Turns answers every poll of the mirror from its last read, which must not outlive the log.
func TestTurnsFollowsTheLog(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	for i, id := range []string{"t1", "t2"} {
		begin(t, "slot", r, "thr", id)
		finish(t, "slot", "thr", id)
		if turns := turnsOf(t, "slot"); len(turns) != i+1 || turns[i].Turn != id {
			t.Fatalf("after %s: %+v", id, turns)
		}
	}
	if a, b := turnsOf(t, "slot"), turnsOf(t, "slot"); &a[0] != &b[0] {
		t.Error("an unchanged log was parsed again")
	}
	if err := Remove("slot"); err != nil {
		t.Fatal(err)
	}
	if turns := turnsOf(t, "slot"); len(turns) != 0 {
		t.Errorf("after the removal: %+v", turns)
	}
}
