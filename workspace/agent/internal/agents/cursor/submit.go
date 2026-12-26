package cursor

// Reading a Terminal send's outcome off the pane. A prompt the TUI rejects at submit (measured
// 2026.10.16: a named model the plan cannot use) first looks accepted for about a second - the
// composer empties and a spinner shows - and then the text comes back into the composer with an
// error row under the model and directory rows:
//
//	→ say hello in one word
//
//	  Composer 2.5 Fast
//	  ~/proj
//
//	  Error: Named models unavailable
//	  Free plans can only use Auto. Switch to Auto or upgrade plans to continue.
//	  hideIcon: true
//	  hideKeybindings: true
//
// 2026.12.23 draws the composer in a box of a background color, and how far the model row sits
// under it depends on the terminal it takes itself to be in: two blank rows (one of them the box's
// padding), or none, the box then edged by half-block characters (measured). Only the color tells
// the box from what is under it, so what reads the draft is given the capture with its escape
// sequences (capture-pane -e).
//
// The pane is what tells a rejection from a turn under way at send time: the JSONL gets the
// user row only once the server takes the turn (3-5 s after the Enter, 2026.12.15), and a
// refused prompt gets none. A turn that started leaves the composer on its placeholder.

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// maxErrorChars bounds the error text handed back to the sender.
const maxErrorChars = 300

// keyHint is the working composer's hint at the right of its first row.
const keyHint = "ctrl+c to stop"

// spinnerRow is the spinner line a running turn draws above the composer: braille cells, a verb
// (Working, Thinking, Reading, ...) and the running token count once there is one.
var spinnerRow = regexp.MustCompile(`(?m)^\s*[\x{2800}-\x{28FF}]+\s+[A-Z][a-z]+(\s+[\d.]+k?\s+tokens)?\s*$`)

// optionRow is a "key: value" line of the toast's options (hideIcon: true), not part of its text.
var optionRow = regexp.MustCompile(`^\w+: (true|false)$`)

// PaneWorking reports whether the pane shows a turn under way, without waiting for the JSONL,
// which says so only once the server has taken the turn (see above).
// The signal is the spinner row among the two non-blank lines directly above the composer (the
// spinner, and the tip 2026.10.16 printed under it), or the "ctrl+c to stop" hint on the
// composer's first row; both are present in 2026.10.22 captures. Anywhere else a spinner-shaped
// line is transcript prose or an unsent draft (below the composer's first row), not status.
func PaneWorking(captured string) bool {
	lines := strings.Split(captured, "\n")
	top := composerTop(lines)
	if top < 0 {
		return false
	}
	if strings.HasSuffix(strings.TrimSpace(lines[top]), keyHint) {
		return true
	}
	for i, seen := top-1, 0; i >= 0 && seen < 2; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if spinnerRow.MatchString(lines[i]) {
			return true
		}
		seen++
	}
	return false
}

// ComposerHolds reports whether the pane's composer still holds the prompt as an unsubmitted
// draft, given the first and last runes of the prompt (head and tail, whitespace removed).
// frame is read as composerDraft reads it, so the model and directory rows under the composer
// never match and a draft wrapped at the pane width is joined back. When the screen has no
// composer it answers false: the old behaviour (the send counts as delivered) is what an
// unrecognised screen gets.
func ComposerHolds(frame, head, tail string) bool {
	d := squash(composerDraft(frame))
	if d == "" {
		return false
	}
	return head != "" && strings.Contains(d, head) || tail != "" && strings.Contains(d, tail)
}

// ComposerDraft reports whether the composer holds any unsent text, whoever typed it.
func ComposerDraft(frame string) bool { return composerDraft(frame) != "" }

// The placeholder is drawn faint, its first cell in reverse video under the cursor; typed text is
// not. So a draft that reads like a placeholder, or starts with blank rows, is not taken for an
// empty box (measured on 2026.12.23).
var (
	composerGhost = regexp.MustCompile(`→ (?:\x1b\[(?:0;)?7m[^\x1b])?\x1b\[(?:0;)?2m[^\x1b]+\x1b\[(?:0|22)m *$`)
	backgroundSGR = regexp.MustCompile(`\x1b\[(?:4[0-7]|10[0-7]|49|48;5;\d+|48;2;\d+;\d+;\d+)m`)
	faintSGR      = regexp.MustCompile(`\x1b\[(?:0;)?2m`)
	// stopHint is keyHint as the composer draws it while a turn runs: faint, at the row's right.
	stopHint = regexp.MustCompile(`\x1b\[(?:0;)?2m` + regexp.QuoteMeta(keyHint) + `\x1b\[(?:0|22)m *$`)
)

// ghostRow reports whether a composer row, escape sequences kept, shows a placeholder.
func ghostRow(row string) bool {
	return composerGhost.MatchString(backgroundSGR.ReplaceAllString(row, ""))
}

// ComposerEmpty is agents.EmptyComposerReader: the composer row shows its placeholder and no menu
// has taken its place.
func (agentImpl) ComposerEmpty(frame string) bool {
	styled := strings.Split(frame, "\n")
	captured := agents.AnsiRe.ReplaceAllString(frame, "")
	top := composerTop(strings.Split(captured, "\n"))
	return top >= 0 && ghostRow(styled[top]) && paneModal(captured) == ""
}

var _ agents.EmptyComposerReader = agentImpl{}

// TypedDraft is agents.TypedDraftReader. The working directory has to close the frame: it is what
// tells the composer from a menu, whose selected row starts with "→" as well.
func (a agentImpl) TypedDraft(m session.Meta, frame string) string {
	captured := agents.AnsiRe.ReplaceAllString(frame, "")
	if !composerAtBottom(captured, cwdForms(m)) || a.ComposerEmpty(frame) {
		return ""
	}
	first, _, _ := strings.Cut(composerDraft(frame), "\n")
	return first
}

var _ agents.TypedDraftReader = agentImpl{}

// TerminalDraft is ComposerDraft for a Terminal pane that shows no modal: a menu row also
// starts with "→", and the free-text gate answers for it.
func TerminalDraft(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged {
		return false
	}
	frame := tmuxx.CapturePaneStyled(session.TmuxName(m.Name))
	captured := agents.AnsiRe.ReplaceAllString(frame, "")
	return paneModal(captured, cwdForms(m)...) == "" && ComposerDraft(frame)
}

// composerDraft is the text typed into the composer, "" when it is empty or not on screen. frame
// is a capture, with its escape sequences or without. With them the rows are those of the box, so
// a draft holding blank rows is whole; a composer drawn without a box ends at the first gap of
// two blank rows.
// The placeholder ("Add a follow-up") and the hint drawn at the right of the first row ("ctrl+c
// to stop" while a turn runs) are not text: a prompt ending in "stop" or "follow-up" must not
// match them.
func composerDraft(frame string) string {
	styled := strings.Split(frame, "\n")
	// Row by row, so that no sequence can join two rows and shift the indexes apart.
	lines := make([]string, len(styled))
	for i, row := range styled {
		lines[i] = agents.AnsiRe.ReplaceAllString(row, "")
	}
	top := composerTop(lines)
	if top < 0 {
		return ""
	}
	// The faint placeholder is an empty box whatever its words and whatever is drawn under it.
	row := stopHint.ReplaceAllString(backgroundSGR.ReplaceAllString(styled[top], ""), "")
	if ghostRow(row) {
		return ""
	}
	rows, boxed := lines[top:], false
	if n := boxRows(styled, top); n > 0 {
		rows, boxed = rows[:n], true
	}
	var draft strings.Builder
	blanks := 0
	for i, ln := range rows {
		ln = strings.TrimSpace(ln)
		if i == 0 {
			ln = strings.TrimSpace(strings.TrimPrefix(ln, "→"))
			ln = strings.TrimSpace(strings.TrimSuffix(ln, keyHint))
		}
		if ln == "" {
			if blanks++; blanks >= 2 && !boxed {
				break
			}
			continue
		}
		blanks = 0
		draft.WriteString(ln)
		draft.WriteByte('\n')
	}
	out := strings.TrimSpace(draft.String())
	// The whole block, not its first row: "Add a follow-up" followed by more rows is a draft. In
	// the box, a row with nothing faint on it was typed, whatever it reads like.
	if (!boxed || faintSGR.MatchString(row)) && slices.Contains(composerMarks, out) {
		return ""
	}
	return out
}

// boxRows is how many rows from top on are drawn in the composer's box, known by its background
// color; 0 when the row at top has none (a capture without escape sequences, or no box).
func boxRows(styled []string, top int) int {
	background, n := false, 0
	for i, row := range styled {
		// Every row from the first one: tmux may carry a color over a line end unrepeated.
		boxed := drawsOnBackground(row, &background)
		if i < top {
			continue
		}
		if !boxed {
			break
		}
		n++
	}
	return n
}

// drawsOnBackground reports whether any cell of a styled row is drawn on a background color, and
// leaves in on whether one is still set at the row's end.
func drawsOnBackground(row string, on *bool) bool {
	drawn := false
	for row != "" {
		loc := agents.AnsiRe.FindStringIndex(row)
		if loc == nil {
			return drawn || *on
		}
		drawn = drawn || *on && loc[0] > 0
		if seq := row[loc[0]:loc[1]]; strings.HasPrefix(seq, "\x1b[") && strings.HasSuffix(seq, "m") {
			*on = backgroundAfter(seq[2:len(seq)-1], *on)
		}
		row = row[loc[1]:]
	}
	return drawn
}

// backgroundAfter is whether a background color is set after an SGR sequence with these
// parameters.
func backgroundAfter(params string, on bool) bool {
	p := strings.Split(params, ";")
	for i := 0; i < len(p); i++ {
		n, err := strconv.Atoi(p[i])
		if err != nil && p[i] != "" {
			continue // a colon form (4:3); "" is 0, the reset
		}
		switch {
		case n == 0 || n == 49:
			on = false
		case n >= 40 && n <= 47 || n >= 100 && n <= 107:
			on = true
		case n == 38 || n == 48 || n == 58:
			// An extended color (text, background, underline): its numbers are not codes of
			// their own, and only 48 is a background.
			on = on || n == 48
			if i+1 < len(p) && p[i+1] == "5" {
				i += 2 // 5;index
			} else {
				i += 4 // 2;r;g;b
			}
		}
	}
	return on
}

// SubmitError is the error cursor printed under its composer after refusing a prompt, "" when
// there is none: the "Error:" row and the lines after it up to the next blank one, without the
// toast's option rows.
func SubmitError(frame string) string {
	lines := strings.Split(agents.AnsiRe.ReplaceAllString(frame, ""), "\n")
	// Only below the composer: an "Error:" line above it is transcript prose.
	top := composerTop(lines)
	if top < 0 {
		return ""
	}
	for i := len(lines) - 1; i > top; i-- {
		first := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(first, "Error:") {
			continue
		}
		parts := []string{first}
		for _, ln := range lines[i+1:] {
			ln = strings.TrimSpace(ln)
			if ln == "" {
				break
			}
			if !optionRow.MatchString(ln) {
				parts = append(parts, ln)
			}
		}
		out := strings.Join(parts, " ")
		if r := []rune(out); len(r) > maxErrorChars {
			out = string(r[:maxErrorChars]) + "…"
		}
		return out
	}
	return ""
}

// composerTop is the index of the last "→" line, -1 when the screen has none.
func composerTop(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "→") {
			return i
		}
	}
	return -1
}

// squash drops every whitespace rune.
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}
