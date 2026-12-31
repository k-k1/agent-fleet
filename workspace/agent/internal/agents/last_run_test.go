package agents

import (
	"testing"
	"time"
)

// Nothing tells when a person's Enter reaches the pane, so a run that follows it at once is not taken
// for the last prompt.
func TestLastPromptAfterAPersonsEnter(t *testing.T) {
	window := PersonEnterWindow
	t.Cleanup(func() { PersonEnterWindow = window; NotePrompt("typed", time.Time{}) })
	run := time.Now()
	last := func() bool { return LastPromptOfRun("typed", run) }
	NotePrompt("typed", run)
	NotePersonEnter("typed")
	if last() {
		t.Error("the run is later than the Enter after it")
	}
	if NotePrompt("typed", run); last() {
		t.Error("the run is later than an Enter that may still come")
	}
	PersonEnterWindow = 0
	if NotePrompt("typed", run); !last() {
		t.Error("the run is not known long after the Enter")
	}
}
