package agy

import (
	"strings"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// PaneMode is the agy composer's mode label read off a captured pane, "" while the composer
// is not drawn (see sessionx.PaneMode).
func PaneMode(s string) string {
	// agy's composer footer (v1.1.4, measured): left "? for shortcuts" (idle) or
	// "esc to cancel" (generating), right "<model>" — "plan · <model>" in plan
	// mode. The footer only exists once the composer is drawn (the "Signing
	// in..." boot screen has none, and text typed into it is eaten), so this
	// doubles as the launch-seed readiness signal, like the other kinds.
	for _, line := range strings.Split(agents.PaneTail(s, 3), "\n") {
		if strings.Contains(line, "? for shortcuts") || strings.Contains(line, "esc to cancel") {
			if strings.Contains(line, "plan · ") {
				return "Plan"
			}
			return "Default"
		}
	}
	return ""
}

// PaneBootScreen reports a screen that loses typed text before the composer exists: the first-run
// screens (PaneSetupScreen), or the "Signing in..." boot screen: a line that is that status alone
// (a braille or quarter-circle spinner glyph may precede it) among the last six non-blank lines of
// a pane with no composer footer, and no login chooser among them. Any other prefix is text:
// "> Signing in..." and "- Signing in..." are a quotation or a list item, not the status. The
// composer being drawn and the chooser (the sign-in is over and waits for a person) are not a boot.
func PaneBootScreen(s string) bool {
	if PaneMode(s) != "" {
		return false
	}
	// The launch prompt's last look asks only this, not PromptModal.
	if PaneSetupScreen(s) {
		return true
	}
	found := false
	for _, line := range strings.Split(agents.PaneTail(s, 6), "\n") {
		if selectorRe.MatchString(line) {
			return false
		}
		found = found || strings.TrimLeftFunc(strings.TrimSpace(line), isSpinner) == "Signing in..."
	}
	return found
}

// isSpinner is a rune that may stand before the status: space, a braille pattern or a quarter circle.
func isSpinner(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x2800 && r <= 0x28FF) || strings.ContainsRune("◐◓◑◒", r)
}
