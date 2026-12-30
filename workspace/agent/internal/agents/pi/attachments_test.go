package pi

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// The Console splits a bubble at this exact spelling (buildImagePrompt for every kind but claude).
func TestPiPromptMessageNamesTheAttachments(t *testing.T) {
	for _, tc := range []struct {
		name, prompt string
		attachments  []string
		want         string
	}{
		{"text only", "look", nil, "look"},
		{"text and files", "look", []string{"/a/paste-1.png", "/a/paste-2-x.log"},
			"look Look at the following file(s): /a/paste-1.png /a/paste-2-x.log"},
		{"files only", "", []string{"/a/paste-1.png"}, "Look at the following file(s): /a/paste-1.png"},
		{"blank paths", "look", []string{"", "  "}, "look"},
	} {
		if got := promptMessage(tc.prompt, tc.attachments); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPiSendsAttachmentsByPath(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Attachments: []string{" "}}); err == nil {
		t.Fatal("Pi accepted a turn with no prompt and no file")
	}
	for _, in := range []agents.TurnInput{
		{Prompt: "look", Attachments: []string{"/a/paste-1.png"}},
		{Attachments: []string{"/a/paste-2-x.log"}},
	} {
		if err := h.Send(in); err != nil {
			t.Fatal(err)
		}
		waitForPiTurn(t, h, agents.TurnCompleted)
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 4 || history.Turns[0].Text != "look Look at the following file(s): /a/paste-1.png" ||
		history.Turns[2].Text != "Look at the following file(s): /a/paste-2-x.log" || len(history.QueuedItems) != 0 {
		t.Fatalf("Pi was not given the attached paths: %+v", history)
	}
}

// The queue keeps the text and the files apart, so "back to input" restores both.
func TestPiUnconfirmedInputKeepsItsAttachments(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	files := []string{"/a/paste-1.png"}
	if err := h.Send(agents.TurnInput{Prompt: "lose reply", Attachments: files, ClientMessageID: "files-1"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnUnknown)
	dropHandle(m.Name)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.QueuedItems) != 1 || history.QueuedItems[0].Text != "lose reply" ||
		!slices.Equal(history.QueuedItems[0].Attachments, files) {
		t.Fatalf("the uncertain input lost its parts: %+v", history.QueuedItems)
	}
}

// After a restart the saved input holds the text and the paths apart, while Pi's history holds
// what was sent; the proof has to compare the latter. The row appears only after the turn ended,
// so nothing but the check at resume can find it.
func TestPiResumeConfirmsAnInputWithAttachments(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "lose reply", Attachments: []string{"/a/paste-1.png"}}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnUnknown)
	dropHandle(m.Name)
	record, err := openStore(m).load()
	if err != nil {
		t.Fatal(err)
	}
	rows := fmt.Sprintf(`{"type":"session","id":%q}
{"type":"message","id":"user-0","message":{"role":"user","content":"lose reply Look at the following file(s): /a/paste-1.png"}}
`, record.Identity.ID)
	if err := os.WriteFile(filepath.Join(openStore(m).dir, record.Identity.File), []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resume(m); err != nil {
		t.Fatal(err)
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 1 || len(history.QueuedItems) != 0 {
		t.Fatalf("native history did not reconcile the receipt: %+v", history)
	}
}

// While the turn runs, and when it is stopped before settling on its own, only the composed text
// finds the input in Pi's history.
func TestPiRunningPromptWithAttachmentsIsRecognised(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "fixture approval with a file", Attachments: []string{"/a/paste-1.png"}}); err != nil {
		t.Fatal(err)
	}
	waitForPiApproval(t, h)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) == 0 || len(history.QueuedItems) != 0 {
		t.Fatalf("the running prompt is not shown exactly once: %+v", history)
	}
	if _, err := h.Interrupt(agents.InterruptOpts{}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCancelled)
	if receipts := agents.DurableQueueItems(m.Name); len(receipts) != 0 {
		t.Fatalf("a received input stayed uncertain after the stop: %+v", receipts)
	}
}

// What promptMessage adds comes off again, so a record of the prompt still matches the turn (#7455).
func TestPromptOfTurnTakesOffTheAttachmentLine(t *testing.T) {
	files := []string{"/p/paste-1.png", "/p/paste-2-a.txt"}
	for _, prompt := range []string{
		"",
		"[block]\nbody\n[/block]\n\nWhat is in it?",
		"Look at the following file(s): /w/existing.txt",
	} {
		message := promptMessage(prompt, files)
		if got, ok := (agentImpl{}).PromptOfTurn(message, files); !ok || got != prompt {
			t.Errorf("the prompt of %q is %q, %v", message, got, ok)
		}
	}
	message := promptMessage("look", files)
	for _, other := range [][]string{nil, {""}, {"/p/paste-9.png"}, files[:1]} {
		if got, ok := (agentImpl{}).PromptOfTurn(message, other); ok {
			t.Errorf("%v took %q off %q", other, got, message)
		}
	}
}
