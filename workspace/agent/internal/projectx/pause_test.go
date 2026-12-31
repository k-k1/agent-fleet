package projectx

import (
	"context"
	"errors"
	"testing"
	"time"
)

// An edit keeps the pause, a pause keeps the edit's revision good, and a delete ends it.
func TestPauseBesideEdits(t *testing.T) {
	home(t)
	ctx := context.Background()
	p := mustCreate(t, Draft{Name: "Checkout"})
	if _, err := SetPaused(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	got, err := Update(ctx, p.ID, p.Revision, Draft{Name: "Payment"})
	if err != nil || !got.Pause.Holds("any") {
		t.Fatalf("after an edit: %+v %v", got, err)
	}
	if err := NoteResumed(ctx, p.ID, "one"); err != nil {
		t.Fatal(err)
	}
	if pause, _ := PauseOf(p.ID); pause.Holds("one") || !pause.Holds("two") {
		t.Errorf("after a resume: %+v", pause)
	}
	first := got.Pause.ID
	if _, err := LiftPause(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := SetPaused(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	// What an earlier pause's stop found says nothing about this one.
	if err := errors.Join(NoteStopped(ctx, p.ID, first), NoteStopping(ctx, p.ID, first, "old")); err != nil {
		t.Fatal(err)
	}
	if pause, _ := PauseOf(p.ID); !pause.Stopping || len(pause.Stopped) != 0 || !pause.Holds("one") {
		t.Errorf("the second pause: %+v", pause)
	}
	if err := Delete(ctx, p.ID, got.Revision); err != nil {
		t.Fatal(err)
	}
	if pause, err := PauseOf(p.ID); err != nil || pause.InForce() {
		t.Errorf("after the delete: %+v %v", pause, err)
	}
}

func TestWhatAPauseHoldsBack(t *testing.T) {
	home(t)
	ctx := context.Background()
	p := mustCreate(t, Draft{Name: "Checkout"})
	prev := now
	t.Cleanup(func() { now = prev })
	at := time.Date(2027, 1, 1, 12, 0, 0, 500, time.UTC)
	now = func() time.Time { return at }
	holds := func(when, session string, since time.Time, want bool) {
		t.Helper()
		pause, err := PauseOf(p.ID)
		if err != nil || pause.HoldsBack(session, since) != want {
			t.Errorf("%s: %+v %v, want %v", when, pause, err, want)
		}
	}
	holds("never paused", "one", at, false)
	step := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := SetPaused(ctx, p.ID)
	step(err)
	step(NoteResumed(ctx, p.ID, "one"))
	takeUp := func(want bool) string {
		t.Helper()
		pause, err := NoteTakenUp(ctx, p.ID, "one")
		if err != nil || (pause != "") != want {
			t.Errorf("taken up: %q %v, want %v", pause, err, want)
		}
		return pause
	}
	if _, err := NoteTakenUp(ctx, p.ID, "one"); !errors.Is(err, ErrPaused) {
		t.Errorf("taken up while paused: %v", err)
	}
	holds("in force", "one", at.Add(time.Hour), true)
	_, err = LiftPause(ctx, p.ID)
	step(err)
	holds("waited at the end", "one", at, true)
	holds("arrived after it", "one", at.Add(time.Nanosecond), false)
	pause := takeUp(true)
	takeUp(false)
	step(NoteNotTakenUp(ctx, p.ID, "pau_earlier", "one"))
	holds("taken up", "one", at, false)
	step(NoteNotTakenUp(ctx, p.ID, pause, "one"))
	holds("taken back", "one", at, true)
	takeUp(true)
	holds("of another session", "two", at, true)
	_, err = SetPaused(ctx, p.ID)
	step(err)
	holds("paused again", "one", at, true)
	step(Delete(ctx, p.ID, p.Revision))
	holds("deleted", "one", at, true)
	holds("arrived after the deletion", "one", at.Add(time.Second), false)
	if pause, _ := PauseOf(p.ID); pause.InForce() {
		t.Error("a deleted project is paused")
	}
	takeUp(true)
	holds("taken up after the deletion", "one", at, false)
}
