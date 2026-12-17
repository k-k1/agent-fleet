package copilot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func startupFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "startup", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every frame is a capture of copilot 1.0.128 in the seconds after launch: a submit it refused
// (wide, and narrow with a pasted prompt), the moment before the refusal shows, a turn taken by
// the next Enter, and the composer after the held prompt was erased.
func TestStartupFrames(t *testing.T) {
	cases := []struct {
		frame         string
		held, running bool
		draft         string
	}{
		{frame: "held", held: true, draft: "reply with OK only"},
		{frame: "held-narrow-paste", held: true, draft: "[Paste #1 - 16 lines]"},
		{frame: "not-yet-refused", draft: "reply with OK only"},
		{frame: "taken-after-refusal", running: true},
		{frame: "erased-after-refusal"},
	}
	var a agentImpl
	for _, c := range cases {
		t.Run(c.frame, func(t *testing.T) {
			s := startupFrame(t, c.frame)
			if got := a.SubmitHeld(s); got != c.held {
				t.Errorf("SubmitHeld = %v, want %v", got, c.held)
			}
			if got := a.TurnRunning(s); got != c.running {
				t.Errorf("TurnRunning = %v, want %v", got, c.running)
			}
			if draft, ok := a.ComposerDraft(s); !ok || draft != c.draft {
				t.Errorf("ComposerDraft = %q, %v; want %q", draft, ok, c.draft)
			}
			if a.SignedOut(s) || a.PromptStuck(s) {
				t.Error("read as a sign-in failure")
			}
		})
	}
}

func TestSubmitHeldRows(t *testing.T) {
	var a agentImpl
	held := startupFrame(t, "held")
	const account = "Managed account policy is still loading."
	for _, other := range []string{"Managed plugin policy is still loading.", "Repository hooks are still loading."} {
		if !a.SubmitHeld(strings.Replace(held, account, other, 1)) {
			t.Errorf("SubmitHeld = false on %q", other)
		}
	}
	// A failed policy fetch is a warning copilot retries by itself; it holds nothing.
	if a.SubmitHeld(strings.Replace(held, account+" Please wait a moment and try again.",
		"Managed account policy could not be refreshed: the managed-settings fetch failed. Retrying automatically.", 1)) {
		t.Error("SubmitHeld on the refresh warning")
	}
	// A turn after the row: copilot has taken prompts since.
	followed := strings.Replace(held, "\n /home/dev/work", "\n ❯ hello\n\n hi\n\n /home/dev/work", 1)
	if followed == held {
		t.Fatal("the frame has no directory row to put a turn over")
	}
	if a.SubmitHeld(followed) {
		t.Error("SubmitHeld on a row a turn has followed")
	}
	// A reply quoting the row is indented under its own mark, not a row of copilot's.
	if a.SubmitHeld(strings.Replace(held, " ! "+account, " ● ! "+account, 1)) {
		t.Error("SubmitHeld on a quoted row")
	}
}

// The startup row stays on screen after its prompt was erased. A later submit that fails on the
// models is the sign-in gate's, not a held one.
func TestSubmitHeldYieldsToALaterLoadFailure(t *testing.T) {
	var a agentImpl
	failed := signinFrame(t, "load-failed")
	older := " ! Managed account policy is still loading. Please wait a moment and try again.\n\n" + loadFailedRow
	s := strings.Replace(failed, loadFailedRow, older, 1)
	if s == failed {
		t.Fatal("the frame has no failure row")
	}
	if a.SubmitHeld(s) {
		t.Error("SubmitHeld over a later load failure")
	}
	if !a.PromptStuck(s) {
		t.Error("PromptStuck = false")
	}
}
