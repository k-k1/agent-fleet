package opencode

import (
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"golang.org/x/text/width"
)

// opencodeStatusAgentRe pulls the current agent from opencode's composer status line
// ("Plan auto · <model> …" / "Build auto · …"), the ground-truth mode the TUI shows.
var opencodeStatusAgentRe = regexp.MustCompile(`([A-Za-z][\w-]*) +auto +·`)

// noProviderLabel is what the composer's status line says until opencode has loaded its provider
// catalogue. The composer is drawn and takes keys by then, but a prompt submitted to it opens the
// "connect a provider" dialog instead of starting a turn, and is lost.
const noProviderLabel = "No provider selected"

// statusFieldRe takes the agent name ("Build auto · ", or "auto " alone on a narrow pane) off a
// status line, leaving the provider field.
var statusFieldRe = regexp.MustCompile(`^(?:[^·]*· |auto )?(.*)$`)

// noProvider reports that a status line's provider field says none is selected: the label alone
// or with its "Connect a provider" hint, or the label cut off by a very narrow pane ("No provider
// sele…"). A model whose name merely contains the words is a provider.
func noProvider(status string) bool {
	field := statusFieldRe.FindStringSubmatch(status)[1]
	if cut, ok := strings.CutSuffix(field, "…"); ok {
		return len(cut) >= len("No provider") && strings.HasPrefix(noProviderLabel, cut)
	}
	rest, ok := strings.CutPrefix(field, noProviderLabel)
	return ok && (rest == "" || strings.TrimLeft(rest, " ") == "Connect a provider")
}

// PaneMode is the opencode composer's mode label read off a captured pane, "" while the composer
// is not drawn or says it has no provider (see sessionx.PaneMode).
func PaneMode(s string) string {
	// Judged on the composer's own status line: the same words in the conversation are not a boot.
	if status, ok := composerStatus(s); ok && noProvider(status) {
		return ""
	}
	// The composer status line ("<Agent> auto · …") sits a few lines above the very
	// bottom (above the border + token/commands footer). The agent name IS the mode.
	if m := opencodeStatusAgentRe.FindStringSubmatch(agents.PaneTail(s, 8)); m != nil {
		return titleFirst(m[1]) // "Plan" / "Build" / …
	}
	return ""
}

var (
	// dialogHeaderRe is the "esc" at the right of an open dialog's title row.
	dialogHeaderRe = regexp.MustCompile(`(?m) {3,}esc( {3,}| *$)`)
	// titleOnlyRe is the tab bar's "+" after a resumed conversation's title.
	titleOnlyRe = regexp.MustCompile(` {3,}\+ *$`)
)

// composerStatus is the text of the composer's status line, and false when the pane holds no
// composer box. The box is found by its shape, not by its characters appearing somewhere: the
// rule "╹▀▀▀" at the left of a line with the bar "┃" at the same column on the two rows above.
// The rule's length is the box's width, so what a sidebar writes beside it is not read.
func composerStatus(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 2; i-- {
		rule := strings.TrimLeft(lines[i], " ")
		rest, ok := strings.CutPrefix(rule, "╹▀")
		if !ok {
			continue
		}
		col := len(lines[i]) - len(rule)
		boxed := strings.Repeat(" ", col) + "┃"
		if !strings.HasPrefix(lines[i-1], boxed) || !strings.HasPrefix(lines[i-2], boxed) {
			continue
		}
		cells := 1 + len([]rune(rest)) - len([]rune(strings.TrimLeft(rest, "▀")))
		return strings.TrimSpace(firstCells(lines[i-1][len(boxed):], cells)), true
	}
	return "", false
}

// firstCells is the start of s that fits in n display cells.
func firstCells(s string, n int) string {
	for i, r := range s {
		w := 1
		if k := width.LookupRune(r).Kind(); k == width.EastAsianWide || k == width.EastAsianFullwidth {
			w = 2
		}
		if n -= w; n < 0 {
			return s[:i]
		}
	}
	return s
}

// PaneBooting reports that the pane shows a TUI that is still starting, so a prompt typed now is
// lost: nothing drawn yet, only the title of a resumed conversation, or a composer whose status
// line is empty or says no provider is selected.
//
// It is deliberately not "PaneMode is empty". PaneMode is also empty for a running TUI that takes
// keys (a dialog, shell mode, a 40-column pane, auto-approve off), and a send must neither wait
// nor be refused there. When in doubt, answer false.
func PaneBooting(s string) bool {
	if status, ok := composerStatus(s); ok {
		if noProvider(status) {
			return true
		}
		// A dialog's blank padding over the status line reads as empty too.
		return status == "" && !dialogHeaderRe.MatchString(s)
	}
	drawn := strings.TrimSpace(s)
	return drawn == "" || (!strings.Contains(drawn, "\n") && titleOnlyRe.MatchString(drawn))
}

// titleFirst upper-cases the first rune ("plan" → "Plan", "build" → "Build").
func titleFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
