package copilot

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Shortly after launch copilot 1.0.128 draws a composer that takes text but refuses the Enter: it
// adds a "! … is still loading" row, keeps the prompt in the composer, writes nothing to
// events.jsonl and never retries. Measured (testdata/startup): an Enter 1.6 s after launch was
// refused and the prompt was still there 54 s later, while a second Enter 2 s later was taken,
// pasted placeholder included. The screen also draws late then: typed text was still missing
// 178 ms after the Enter, so an empty composer alone does not prove a submit went through.

// startupRefusals open the rows of that refusal. The first is captured; the other two are read
// from the 1.0.128 bundle, where they refuse the same submit.
var startupRefusals = []string{
	"! Managed account policy is still loading.",
	"! Managed plugin policy is still loading.",
	"! Repository hooks are still loading.",
}

// SubmitHeld is agents.SubmitGate. A draft typed in the terminal under a row that no turn has
// followed yet reads the same.
func (a agentImpl) SubmitHeld(pane string) bool {
	_, draft, ok := composerBox(pane)
	return ok && draft != "" && a.Refused(pane)
}

// Refused is agents.SubmitGate.
func (agentImpl) Refused(pane string) bool {
	above, _, ok := composerBox(pane)
	return ok && standingNotice(above, startupRefusals)
}

// How the 1.0.128 composer shows a paste, measured except the saved one (read from the bundle):
// up to pasteInlineLines lines as typed, wrapped, and scrolled to its end when it outgrows the
// composer; more lines as one "[Paste #n - m lines]" item; a paste of many KiB as a
// "[Saved pasted content …]" item.
const (
	pasteInlineLines = 10
	savedPasteBytes  = 4096
	// minScrolled is how much of the end of a prompt a scrolled composer has to show to be
	// taken for it.
	minScrolled = 40
)

// The paste items, matched without whitespace: a narrow pane wraps them.
var (
	pasteItem      = regexp.MustCompile(`^\[Paste#\d+-(\d+)lines\]$`)
	savedPasteItem = regexp.MustCompile(`^\[Savedpastedcontenttoworkspace\(.*\)id=\d+\]$`)
)

// squash is s without whitespace, which wrapping and tab expansion change.
func squash(s string) string { return strings.Join(strings.Fields(s), "") }

// asPasteItem reports draft being the item copilot shows in place of a paste of text.
func asPasteItem(text, draft string) bool {
	shown := squash(draft)
	text = strings.TrimRight(text, "\r\n")
	if m := pasteItem.FindStringSubmatch(shown); m != nil {
		lines := strings.Count(text, "\n") + 1
		return lines > pasteInlineLines && m[1] == strconv.Itoa(lines)
	}
	return savedPasteItem.MatchString(shown) && len(text) > savedPasteBytes
}

// OwnDraft is agents.SubmitGate.
func (agentImpl) OwnDraft(text, draft string) bool {
	whole, shown := squash(text), squash(draft)
	// First: a prompt may itself read like one of the paste items.
	if shown != "" && shown == whole || asPasteItem(text, draft) {
		return true
	}
	return utf8.RuneCountInString(shown) >= minScrolled && strings.HasSuffix(whole, shown)
}

// TurnRunning is agents.SubmitGate. A narrow pane loses the word "Working" first, so the footer
// is read by its interrupt hint.
func (agentImpl) TurnRunning(pane string) bool {
	lines, _, bottom, ok := composerRules(pane)
	return ok && bottom+1 < len(lines) && strings.Contains(lines[bottom+1], "ctrl+c interrupt")
}

// EraseKeys is agents.SubmitGate. ctrl+u empties the cursor's line, wrapped rows and a pasted
// item included (measured), so it takes a prompt of one line or one shown as an item. Several
// lines shown as typed have no such key, also when they read like an item. ctrl+e must not be
// added: on an empty composer it opens the environment dialog.
func (agentImpl) EraseKeys(text, draft string) []string {
	if strings.ContainsAny(text, "\r\n") && (squash(text) == squash(draft) || !asPasteItem(text, draft)) {
		return nil
	}
	return []string{"C-u"}
}

// standingNotice reports one of copilot's " ! " rows that opens with one of prefixes and that no
// turn or failed model load has followed: the row stays on screen after its prompt is erased, and
// a later failure is the sign-in gate's to judge. A narrow pane wraps such a row onto rows
// indented by three spaces.
func standingNotice(above []string, prefixes []string) bool {
	for i := len(above) - 1; i >= 0; i-- {
		if strings.HasPrefix(above[i], turnRow) || strings.HasPrefix(above[i], loadFailedRow) {
			return false
		}
		if !strings.HasPrefix(above[i], " ! ") {
			continue
		}
		words := strings.Fields(withoutScrollbar(above[i]))
		for j := i + 1; j < len(above) && strings.HasPrefix(above[j], "   "); j++ {
			more := strings.Fields(withoutScrollbar(above[j]))
			if len(more) == 0 {
				break
			}
			words = append(words, more...)
		}
		row := strings.Join(words, " ")
		for _, p := range prefixes {
			if strings.HasPrefix(row, p) {
				return true
			}
		}
	}
	return false
}

func withoutScrollbar(line string) string { return strings.TrimRight(line, " ┃│") }
