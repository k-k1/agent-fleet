package opencode

import (
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// opencodeStatusAgentRe pulls the current agent from opencode's composer status line
// ("Plan auto · <model> …" / "Build auto · …"), the ground-truth mode the TUI shows.
var opencodeStatusAgentRe = regexp.MustCompile(`([A-Za-z][\w-]*) +auto +·`)

// noProviderLabel is what the composer's status line says until opencode has loaded its provider
// catalogue. The composer is drawn and takes keys by then, but a prompt submitted to it opens the
// "connect a provider" dialog instead of starting a turn, and is lost (#6368).
const noProviderLabel = "No provider selected"

// PaneMode is the opencode composer's mode label read off a captured pane, "" while the composer
// is not drawn or cannot take a prompt yet (see sessionx.PaneMode).
func PaneMode(s string) string {
	// The composer status line ("<Agent> auto · …") sits a few lines above the very
	// bottom (above the border + token/commands footer). The agent name IS the mode.
	// PaneTail answers bottom-up, so the first match is the lowest one.
	for _, line := range strings.Split(agents.PaneTail(s, 8), "\n") {
		if m := opencodeStatusAgentRe.FindStringSubmatch(line); m != nil {
			// Judged on the status line alone: the same words in the conversation are not a boot.
			if strings.Contains(line, noProviderLabel) {
				return ""
			}
			return titleFirst(m[1]) // "Plan" / "Build" / …
		}
	}
	return ""
}

const (
	// composerBorder is the rule under the composer box; the status line is the row above it.
	composerBorder = "╹▀"
	// bootMaxLines is the most non-blank lines a pane without a composer may hold and still count
	// as starting: a resumed conversation shows its title before the composer (measured, 2.5.1).
	bootMaxLines = 3
	// sidebarGap is the indent after the composer's left bar from which the text on that row
	// belongs to the sidebar, not to the status line.
	sidebarGap = 10
)

// PaneBooting reports that the pane shows a TUI that is still starting, so a prompt typed now is
// lost: nothing drawn yet, no composer and next to nothing else, or a composer whose status line
// is empty or says no provider is selected.
//
// It is deliberately not "PaneMode is empty". PaneMode is also empty for a running TUI that takes
// keys (a dialog, shell mode, a 40-column pane, auto-approve off), and a send must not wait there.
// When in doubt, answer false. All shapes measured on 2.5.1 (testdata/boot/).
func PaneBooting(s string) bool {
	lines := strings.Split(s, "\n")
	border, drawn := -1, 0
	for i, l := range lines {
		if strings.TrimSpace(l) != "" {
			drawn++
		}
		if strings.Contains(l, composerBorder) {
			border = i
		}
	}
	if border < 0 {
		return drawn <= bootMaxLines
	}
	if border == 0 {
		return false
	}
	_, row, ok := strings.Cut(lines[border-1], "┃")
	if !ok {
		return false // something covers the status line: not a boot frame
	}
	text := strings.TrimLeft(row, " ")
	return text == "" || len(row)-len(text) >= sidebarGap || strings.Contains(text, noProviderLabel)
}

// titleFirst upper-cases the first rune ("plan" → "Plan", "build" → "Build").
func titleFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
