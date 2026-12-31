package projectx

import (
	"context"
	"testing"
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
	if err := Delete(ctx, p.ID, got.Revision); err != nil {
		t.Fatal(err)
	}
	if pause, err := PauseOf(p.ID); err != nil || pause.InForce() {
		t.Errorf("after the delete: %+v %v", pause, err)
	}
}
