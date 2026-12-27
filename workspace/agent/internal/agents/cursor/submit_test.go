package cursor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The captures are cursor 2026.10.16 panes of one send ("say hello in one word", pasted, 200 ms,
// Enter), on a Free plan: with a named model the TUI took the prompt for about a second and then
// put it back in the composer under an error; with Auto it ran. head and tail are the first and
// last 12 runes of that line without whitespace, the way the sender compares it.
const (
	submitHead = "sayhelloinon"
	submitTail = "lloinoneword"
)

func TestComposerHoldsTheRejectedPrompt(t *testing.T) {
	for file, want := range map[string]bool{
		"pane-submit-typed.txt":     true,  // pasted, Enter not yet pressed
		"pane-submit-rejected.txt":  true,  // handed back with the error row
		"pane-submit-composing.txt": false, // the first second: composer emptied, spinner up
		"pane-submit-working.txt":   false, // Auto: the turn under way
		"pane-submit-answered.txt":  false, // Auto: answered, the prompt only echoed above
		"pane-composer-narrow.txt":  false, // an idle composer
	} {
		if got := ComposerHolds(readPane(t, file), submitHead, submitTail); got != want {
			t.Errorf("%s: ComposerHolds = %v, want %v", file, got, want)
		}
	}
}

// A frame without a composer (a version that draws it differently) is not read as a rejection,
// and an empty prompt matches nothing.
func TestComposerHoldsFailsOpen(t *testing.T) {
	if ComposerHolds("some other screen\nsay hello in one word\n", submitHead, submitTail) {
		t.Error("a screen with no composer read as a held draft")
	}
	if ComposerHolds(readPane(t, "pane-submit-rejected.txt"), "", "") {
		t.Error("an empty prompt read as a held draft")
	}
}

// The model row, the directory row and the error under the composer are not the draft: a prompt
// whose ends the error text happens to contain is not held once the composer is empty.
func TestComposerHoldsIgnoresTheRowsUnderIt(t *testing.T) {
	pane := strings.Replace(readPane(t, "pane-submit-rejected.txt"), "say hello in one word", "", 1)
	if ComposerHolds(pane, "Freeplans", "Auto.") {
		t.Error("the error row under the composer read as the draft")
	}
}

func TestSubmitErrorCarriesTheToastText(t *testing.T) {
	got := SubmitError(readPane(t, "pane-submit-rejected.txt"))
	want := "Error: Named models unavailable Free plans can only use Auto. Switch to Auto or upgrade plans to continue."
	if got != want {
		t.Errorf("SubmitError = %q, want %q", got, want)
	}
	for _, f := range []string{"pane-submit-typed.txt", "pane-submit-working.txt", "pane-submit-answered.txt"} {
		if got := SubmitError(readPane(t, f)); got != "" {
			t.Errorf("%s: SubmitError = %q, want none", f, got)
		}
	}
	// An "Error:" line in the transcript above the composer is prose, not the toast.
	prose := "  Error: something the assistant quoted\n\n  → Add a follow-up\n\n  Auto\n  ~/proj\n"
	if got := SubmitError(prose); got != "" {
		t.Errorf("SubmitError read transcript prose: %q", got)
	}
}

// The placeholder and the working composer's key hint are not a draft. A peer message ends in
// the sender's last line, so a body ending in "stop" or "follow-up" must not match the idle or
// working composer and turn a normal send into a held one.
func TestComposerHoldsIgnoresThePlaceholderAndKeyHint(t *testing.T) {
	for _, f := range []string{"pane-submit-working.txt", "pane-submit-answered.txt", "pane-composer-narrow.txt"} {
		pane := readPane(t, f)
		for _, ends := range [][2]string{{"[agent-fleet", "stop"}, {"[agent-fleet", "follow-up"}, {"Addafollow", "ollow-up"}} {
			if ComposerHolds(pane, ends[0], ends[1]) {
				t.Errorf("%s: ComposerHolds(%q, %q) = true, want false", f, ends[0], ends[1])
			}
		}
	}
	// A real draft still matches, and carries no hint of its own.
	if !ComposerHolds(readPane(t, "pane-submit-rejected.txt"), "[agent-fleet", "lloinoneword") {
		t.Error("the rejected draft no longer matches by its tail")
	}
}

func TestComposerDraftSeesOnlyTypedText(t *testing.T) {
	for file, want := range map[string]bool{
		"pane-submit-typed.txt":     true,
		"pane-submit-rejected.txt":  true,
		"pane-submit-composing.txt": false,
		"pane-submit-working.txt":   false,
		"pane-submit-answered.txt":  false,
		"pane-composer-narrow.txt":  false,
	} {
		if got := ComposerDraft(readPane(t, file)); got != want {
			t.Errorf("%s: ComposerDraft = %v, want %v", file, got, want)
		}
	}
	if ComposerDraft("no composer here\n") {
		t.Error("a screen with no composer read as a draft")
	}
}

// A draft that merely starts with the placeholder's words is still a draft.
func TestComposerDraftKeepsTextThatStartsLikeThePlaceholder(t *testing.T) {
	const typed = "Add a follow-up regression test for this bug"
	for _, f := range []string{"pane-submit-rejected.txt", "pane-submit-typed.txt"} {
		pane := strings.Replace(readPane(t, f), "say hello in one word", typed, 1)
		if !ComposerDraft(pane) {
			t.Errorf("%s: ComposerDraft = false for %q", f, typed)
		}
		if !ComposerHolds(pane, "Addafollow-up", "forthisbug") {
			t.Errorf("%s: ComposerHolds = false for %q", f, typed)
		}
	}
	// Wrapped over two rows, the second row is part of the draft too.
	wrapped := "  → Add a follow-up regression\n  test for this bug\n\n\n  Auto\n  ~/proj\n"
	if !ComposerHolds(wrapped, "Addafollow-up", "forthisbug") {
		t.Error("a wrapped draft starting with the placeholder's words was not held")
	}
	// The first row is exactly the placeholder and the rest follows on the next row.
	broken := "  → Add a follow-up\n  regression test for this bug\n\n\n  Auto\n  ~/proj\n"
	if !ComposerDraft(broken) || !ComposerHolds(broken, "Addafollow-up", "forthisbug") {
		t.Error("a draft whose first row equals the placeholder was read as empty")
	}
}

// PaneWorking is what tells a turn under way from an idle composer without the JSONL.
// pane-working-turn.txt / pane-interrupted.txt are 2026.10.22 captures of one prompt
// before and after Ctrl+C (the prompt comes back into the composer as a draft).
func TestPaneWorking(t *testing.T) {
	for file, want := range map[string]bool{
		"pane-working-turn.txt":    true,  // spinner row with a token count
		"pane-submit-working.txt":  true,  // 2026.10.16: bare spinner row and the ctrl+c hint
		"pane-interrupted.txt":     false, // back on the composer, prompt as a draft
		"pane-submit-typed.txt":    false,
		"pane-submit-answered.txt": false,
		"pane-composer-narrow.txt": false,
	} {
		if got := PaneWorking(readPane(t, file)); got != want {
			t.Errorf("%s: PaneWorking = %v, want %v", file, got, want)
		}
	}
	// Each signal on its own, so removing either branch fails: a version without the hint, and
	// one without the spinner row.
	noHint := "  some output\n\n ⠠⠜ Working  286 tokens\n\n  → Add a follow-up\n\n  Auto\n"
	bare := "  some output\n\n ⠀⠞ Working\n    Tip: Use /plan to plan.\n\n  → Add a follow-up\n\n  Auto\n"
	hintOnly := "  → Add a follow-up      ctrl+c to stop\n\n  Auto\n"
	for name, pane := range map[string]string{"spinner with tokens": noHint, "bare spinner + tip": bare, "hint only": hintOnly} {
		if !PaneWorking(pane) {
			t.Errorf("%s: not recognised as working", name)
		}
	}
	// Spinner-shaped text that is not status: plain prose, an answer that quotes a spinner row
	// far above the composer, and an unsent draft that contains one.
	spin := " ⠠⠜ Working  286 tokens\n"
	for name, pane := range map[string]string{
		"prose":         "  Working  5 tokens\n  → Add a follow-up\n",
		"quoted answer": spin + "  first line of prose\n  second line of prose\n\n  → Add a follow-up\n\n  Auto\n",
		"draft":         "  answer\n\n  → " + "fix this:\n" + spin + "\n  Auto\n",
	} {
		if PaneWorking(pane) {
			t.Errorf("%s: read as working", name)
		}
	}
}

// The styled screens are captures of 2026.12.23 (capture-pane -e): only the placeholder is faint.
func TestComposerEmpty(t *testing.T) {
	empty := readPane(t, "pane-composer-styled-empty.txt")
	for name, c := range map[string]struct {
		frame string
		want  bool
	}{
		"placeholder":                    {empty, true},
		"the placeholder after a turn":   {strings.Replace(empty, "lan, search, build anything", "dd a follow-up", 1), true},
		"the placeholder's words, typed": {readPane(t, "pane-composer-styled-typed-placeholder.txt"), false},
		"a draft that starts blank":      {readPane(t, "pane-composer-styled-blank-rows.txt"), false},
		"a capture with no styles":       {readPane(t, "pane-submit-answered.txt"), false},
		"an approval menu":               {readPane(t, "pane-approval.txt"), false},
		"no composer":                    {"no composer here\n", false},
	} {
		if got := (agentImpl{}).ComposerEmpty(c.frame); got != c.want {
			t.Errorf("%s: ComposerEmpty = %v, want %v", name, got, c.want)
		}
	}
}

// Only text that is surely typed: a slash command sent behind it is then taken for a prompt.
func TestTypedDraft(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	m := session.Meta{Name: "cursor-draft", Dir: filepath.Join(home, "proj"), Kind: session.KindCursor}
	typed := readPane(t, "pane-composer-styled-typed-placeholder.txt")
	// The captures from a git repository print "~/proj · main" under the box.
	inGit := readPane(t, "pane-composer-styled-halfblock-typed.txt")
	longBranch := strings.Replace(inGit, "~/proj · main",
		"~/proj ·\n  feature/a-very-long-branch-name-t\n  hat-has-to-wrap-on-a-narrow-pane-\n  0123456789", 1)
	for name, c := range map[string]struct{ frame, want string }{
		"typed, git repository":             {inGit, "say hello in one word"},
		"typed, the directory row wrapped":  {readPane(t, "pane-composer-styled-wrapped-typed.txt"), "a long draft that must wrap over"},
		"typed, a long branch":              {longBranch, "say hello in one word"},
		"empty, git repository":             {readPane(t, "pane-composer-styled-halfblock-empty.txt"), ""},
		"empty after a turn":                {readPane(t, "pane-composer-styled-after-turn.txt"), ""},
		"empty while a turn runs":           {readPane(t, "pane-composer-styled-working.txt"), ""},
		"typed":                             {strings.Replace(typed, "Add a follow-up", "fix the", 1), "fix the"},
		"a placeholder":                     {readPane(t, "pane-composer-styled-empty.txt"), ""},
		"a draft that starts blank":         {readPane(t, "pane-composer-styled-blank-rows.txt"), "after blank lines"},
		"a placeholder no list here names":  {strings.Replace(readPane(t, "pane-composer-styled-empty.txt"), "lan, search, build anything", "ick a task", 1), ""},
		"an approval menu":                  {readPane(t, "pane-approval.txt"), ""},
		"a menu's row, no composer below":   {"  Pick a model\n\n  → Auto\n    Composer 2.5\n", ""},
		"an error printed under the prompt": {readPane(t, "pane-submit-rejected.txt"), ""},
		"no composer":                       {"no composer here\n", ""},
	} {
		if got := (agentImpl{}).TypedDraft(m, c.frame); got != c.want {
			t.Errorf("%s: TypedDraft = %q, want %q", name, got, c.want)
		}
	}
}

// The styled captures of 2026.12.23: under the composer's box come the model and directory rows,
// with no, one or two blank rows between, and none of them is the draft.
func TestComposerDraftOnTheBoxedComposer(t *testing.T) {
	empty := readPane(t, "pane-composer-styled-empty.txt")
	noBox := backgroundSGR.ReplaceAllString(empty, "")
	for name, c := range map[string]struct {
		frame string
		want  bool
	}{
		"empty at launch":                  {empty, false},
		"empty, half-block edges":          {readPane(t, "pane-composer-styled-halfblock-empty.txt"), false},
		"typed, half-block edges":          {readPane(t, "pane-composer-styled-halfblock-typed.txt"), true},
		"empty after a turn":               {readPane(t, "pane-composer-styled-after-turn.txt"), false},
		"empty while a turn runs":          {readPane(t, "pane-composer-styled-working.txt"), false},
		"a placeholder no list here names": {strings.Replace(empty, "lan, search, build anything", "ick a task", 1), false},
		"a placeholder, no box color":      {noBox, false},
		"a box in a bright basic color":    {strings.ReplaceAll(strings.Replace(empty, "lan, search, build anything", "ick a task", 1), "48;5;233m", "100m"), false},
		"the placeholder's words, typed":   {readPane(t, "pane-composer-styled-typed-placeholder.txt"), true},
		"another placeholder, turn runs":   {strings.Replace(readPane(t, "pane-composer-styled-working.txt"), "dd a follow-up", "dd one more", 1), false},
		"a draft that starts blank":        {readPane(t, "pane-composer-styled-blank-rows.txt"), true},
		"a wrapped draft":                  {readPane(t, "pane-composer-styled-wrapped-typed.txt"), true},
	} {
		if got := ComposerDraft(c.frame); got != c.want {
			t.Errorf("%s: ComposerDraft = %v, want %v (draft %q)", name, got, c.want, composerDraft(c.frame))
		}
	}
}

// Nothing under the box is held, however short the prompt: before the box was read, a prompt
// that the model or directory row happens to contain stayed "held" after it had gone in.
func TestComposerHoldsOnTheBoxedComposer(t *testing.T) {
	for _, f := range []string{
		"pane-composer-styled-after-turn.txt", "pane-composer-styled-working.txt",
		"pane-composer-styled-halfblock-empty.txt",
	} {
		for _, s := range []string{"Auto", "RunEverything", "main"} {
			if ComposerHolds(readPane(t, f), s, s) {
				t.Errorf("%s: ComposerHolds(%q) = true, want false", f, s)
			}
		}
	}
	typedMark := readPane(t, "pane-composer-styled-typed-placeholder.txt")
	if !ComposerHolds(typedMark, "Addafollow-u", "dafollow-up") {
		t.Error("typed text that reads like the placeholder was not held")
	}
	halfTyped := readPane(t, "pane-composer-styled-halfblock-typed.txt")
	if !ComposerHolds(halfTyped, "sayhelloinon", "lloinoneword") || ComposerHolds(halfTyped, "▀▀▀▀", "Auto") {
		t.Errorf("half-block draft = %q", composerDraft(halfTyped))
	}
	wrapped := readPane(t, "pane-composer-styled-wrapped-typed.txt")
	if !ComposerHolds(wrapped, "alongdrafttha", "boxforsure") {
		t.Error("a wrapped draft in the box was not held")
	}
	if ComposerHolds(wrapped, "Auto", "RunEverything") {
		t.Error("the rows under the box read as the draft")
	}
	// A refused prompt comes back into the box, with the error under the model and directory rows.
	rejected := wrapped + "\n  \x1b[31mError: Named models unavailable\x1b[39m\n"
	if !ComposerHolds(rejected, "alongdrafttha", "boxforsure") || ComposerHolds(rejected, "Error:", "unavailable") {
		t.Errorf("rejected draft = %q", composerDraft(rejected))
	}
	if got := SubmitError(rejected); got != "Error: Named models unavailable" {
		t.Errorf("SubmitError on a styled frame = %q", got)
	}
}

// tmux does not have to repeat a color on the next row, and a foreground color's numbers are not
// a background.
func TestBoxRows(t *testing.T) {
	for name, c := range map[string]struct {
		frame string
		want  int
	}{
		"color ends at a blank row":  {"\x1b[48;5;233m → a\n\n   b\n\x1b[49m\n  Auto\n", 1},
		"color carried to next row":  {"\x1b[48;5;233m → a\n   b\n\x1b[49m  Auto\n", 2},
		"color set above the box":    {"\x1b[48;5;233m   \n → a\n   b\n\x1b[49m  Auto\n", 2},
		"truecolor":                  {" \x1b[48;2;30;30;30m → a \x1b[49m\n  Auto\n", 1},
		"basic color":                {" \x1b[100m → a \x1b[0m\n  Auto\n", 1},
		"foreground truecolor":       {"\x1b[38;2;48;100;40m → a\x1b[39m\n  Auto\n", 0},
		"foreground 256, background": {"\x1b[38;5;40;48;5;233m → a \x1b[0m\n  Auto\n", 1},
		"reset with no parameter":    {"\x1b[48;5;233m → a \x1b[m\n  Auto\n", 1},
		"colon underline":            {"\x1b[48;5;233m\x1b[4:3m → a\n   b \x1b[0m\n  Auto\n", 2},
		"no color":                   {"  → a\n  b\n", 0},
	} {
		styled := strings.Split(c.frame, "\n")
		top := composerTop(strings.Split(agents.AnsiRe.ReplaceAllString(c.frame, ""), "\n"))
		if top < 0 {
			t.Fatalf("%s: no composer row", name)
		}
		if got := boxRows(styled, top); got != c.want {
			t.Errorf("%s: boxRows = %d, want %d", name, got, c.want)
		}
	}
}
