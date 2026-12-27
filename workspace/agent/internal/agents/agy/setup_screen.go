package agy

import (
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// SetupScreenState is the blocking state and terminalState of a session on agy's first-run
// screens (color scheme, terms of service).
const SetupScreenState = "agy_setup"

// PaneSetupScreen reports agy's first-run screens on the visible pane. A home whose onboarding
// record is missing or incomplete opens a session on them: no composer exists, typed text is lost
// and the Enter moves the focused control, so a blind send on the terms screen turns the
// data-collection opt-in on (measured, 1.6.4).
//
// All three parts must be there (title, buttons, key hint) with no composer footer, so a reply
// that quotes a title while another dialog hides the composer does not match.
func PaneSetupScreen(s string) bool {
	if PaneMode(s) != "" {
		return false
	}
	var title, buttons, hint bool
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		// The focused button loses its brackets to a ">" marker, so compare the bare words.
		switch words := strings.Join(strings.Fields(strings.NewReplacer("[", " ", "]", " ", ">", " ").Replace(t)), " "); {
		case t == "Terms of Service & Data Use", strings.HasPrefix(t, "Choose your color scheme:"):
			title = true
		case words == "Next", words == "Previous Next", words == "Previous Done":
			buttons = true
		case strings.Contains(t, "↑/↓ Navigate"):
			hint = true
		}
	}
	return title && buttons && hint
}

// onSetupScreen reads the session's pane for PaneSetupScreen. A Managed session has no pane.
func onSetupScreen(m session.Meta) bool {
	return m.DriverKind() != session.DriverManaged && PaneSetupScreen(capturePaneFrame(session.TmuxName(m.Name)))
}

// TerminalState is the mirror's terminalState for m: SetupScreenState while the first-run screens
// are up, "" otherwise.
func TerminalState(m session.Meta) string {
	if onSetupScreen(m) {
		return SetupScreenState
	}
	return ""
}
