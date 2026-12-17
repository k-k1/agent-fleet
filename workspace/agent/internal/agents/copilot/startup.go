package copilot

import "strings"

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
func (agentImpl) SubmitHeld(pane string) bool {
	above, draft, ok := composerBox(pane)
	return ok && draft != "" && standingNotice(above, startupRefusals)
}

// TurnRunning is agents.SubmitGate. A narrow pane loses the word "Working" first, so the footer
// is read by its interrupt hint.
func (agentImpl) TurnRunning(pane string) bool {
	lines, _, bottom, ok := composerRules(pane)
	return ok && bottom+1 < len(lines) && strings.Contains(lines[bottom+1], "ctrl+c interrupt")
}

// EraseKeys is agents.SubmitGate: ctrl+u empties the cursor's line (a pasted placeholder goes
// with it) and Backspace joins it to the one above. ctrl+e must not be added: on an empty
// composer it opens the environment dialog.
func (agentImpl) EraseKeys() []string { return []string{"C-u", "BSpace"} }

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
