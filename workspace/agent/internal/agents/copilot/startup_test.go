package copilot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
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

func TestOwnDraft(t *testing.T) {
	var a agentImpl
	long := strings.Repeat("alpha beta gamma delta ", 40)
	sixteen := strings.Repeat("row\n", 16)
	for _, c := range []struct {
		name, text, draft string
		want              bool
	}{
		{"as typed", "reply with OK only", "reply with OK only", true},
		{"wrapped and tabs expanded", "one\ttwo three", "one    two\n  three", true},
		{"scrolled to its end", long, long[len(long)-200:], true},
		{"a short end of it", long, "gamma delta", false},
		{"a part that is not the end", long, long[:200], false},
		{"other words", "reply with OK only", "reply with OK", false},
		{"empty", "x", "", false},
		{"a prompt reading like a paste item", "[Paste #1 - 16 lines]", "[Paste #1 - 16 lines]", true},
		{"a prompt reading like a saved paste", "[Saved pasted content to workspace (5.0 kB) id=1]", "[Saved pasted content to workspace (5.0 kB) id=1]", true},
		{"paste item", sixteen, "[Paste #1 - 16 lines]", true},
		{"paste item wrapped", sixteen, "[Paste #12 - 16\n  lines]", true},
		{"paste item of another length", sixteen, "[Paste #1 - 17 lines]", false},
		{"paste item for a short prompt", "a\nb", "[Paste #1 - 2 lines]", false},
		{"saved paste", strings.Repeat("x", 5000), "[Saved pasted content to workspace (5.0 kB) id=1]", true},
		{"saved paste for a short prompt", "x", "[Saved pasted content to workspace (5.0 kB) id=1]", false},
	} {
		if got := a.OwnDraft(c.text, c.draft); got != c.want {
			t.Errorf("%s: OwnDraft = %v, want %v", c.name, got, c.want)
		}
	}
}

// A captured composer scrolled to the end of a long prompt: what it shows is the prompt's end.
func TestOwnDraftOnAScrolledComposer(t *testing.T) {
	var a agentImpl
	text := strings.Repeat("これは長い日本語の起動指示です。Issue を読んで実装し、テストを足してから PR を出してください。", 25)
	draft, ok := a.ComposerDraft(startupFrame(t, "scrolled"))
	if !ok || utf8.RuneCountInString(draft) >= utf8.RuneCountInString(text) {
		t.Fatalf("draft = %q, %v: want a part of the prompt", draft, ok)
	}
	if !a.OwnDraft(text, draft) {
		t.Errorf("OwnDraft = false for %q", draft)
	}
}

// One press takes a line or an item; several lines typed as they are have no such key.
func TestEraseKeys(t *testing.T) {
	var a agentImpl
	for _, c := range []struct {
		name, text, draft string
		want              bool
	}{
		{"one line", "reply with OK only", "reply with OK only", true},
		{"one long line, wrapped", "alpha beta", "alpha\n  beta", true},
		{"a paste item", strings.Repeat("row\n", 16), "[Paste #1 - 16\n  lines]", true},
		{"a saved paste item", strings.Repeat("x\n", 3000), "[Saved pasted content to workspace (5.0 kB) id=1]", true},
		{"two lines reading like an item", "[Paste #1 - 16\nlines]", "[Paste #1 - 16\n  lines]", false},
		{"two lines reading like a saved item", "[Saved pasted content to\nworkspace (5.0 kB) id=1]", "[Saved pasted content to\n  workspace (5.0 kB) id=1]", false},
		{"long lines reading like a saved item", "[Saved pasted content to workspace (" + strings.Repeat("x", 5000) + "\n) id=1]", "[Saved pasted content to workspace (" + strings.Repeat("x", 5000) + "\n  ) id=1]", false},
		{"an item that is not this text's", "one\ntwo", "[Paste #1 - 16 lines]", false},
		{"several lines", "one\ntwo", "one\n  two", false},
		{"several lines, carriage returns", "one\rtwo", "one\n  two", false},
	} {
		if got := a.EraseKeys(c.text, c.draft) != nil; got != c.want {
			t.Errorf("%s: erasable = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTypedDraft(t *testing.T) {
	for name, want := range map[string]string{"held": "reply with OK only", "erased-after-refusal": ""} {
		if got := (agentImpl{}).TypedDraft(session.Meta{}, startupFrame(t, name)); got != want {
			t.Errorf("%s: TypedDraft = %q, want %q", name, got, want)
		}
	}
	if got := (agentImpl{}).TypedDraft(session.Meta{}, "no composer here\n"); got != "" {
		t.Errorf("a screen with no composer read as the draft %q", got)
	}
}
