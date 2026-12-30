package tmuxx

import (
	"regexp"
	"strings"
	"unicode"
)

// AnsiRe matches the CSI/escape sequences and lone control chars Ink emits while
// redrawing, so flow output can be scraped as plain text.
//
// The OSC alternative must come first and consume the whole sequence: claude prints
// its authorize URL as an OSC 8 hyperlink (ESC ] 8 ;; URL BEL URL ESC ] 8 ;; BEL), and
// stripping only ESC and BEL leaves "]8;;URLURL]8;;", which the URL scrape reads as one
// URL with a corrupted state parameter, so the sign-in page refuses it.
var AnsiRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b\[[0-9:;?]*[ -/]*[@-~]|\x1b[()][AB012]|\x1b[<>=]|[\x00-\x08\x0b\x0c\x0e-\x1f]`)

// StyledRows splits a capture-pane -e frame into its rows, as captured and without the escape
// sequences.
func StyledRows(styled string) (rows, plain []string) {
	rows = strings.Split(styled, "\n")
	plain = make([]string, len(rows))
	for i, row := range rows {
		plain[i] = AnsiRe.ReplaceAllString(row, "")
	}
	return rows, plain
}

// OnlyGhostText reports that claude's input box, whose prompt "❯" is on rows[prompt] and whose last
// row is rows[last], shows claude's ghost text and nothing else: a suggested prompt, or "Message
// @<agent>…" while a background agent is selected. The ghost text is faint. Claude renders its
// first cell in reverse video while the cursor is at the start and paints the rest faint (measured
// on 2.1.332 and 2.1.358); an ordinary draft has visible text outside the faint span even if the
// cursor is at its start.
//
// The style is followed from the top of the frame, not read per row: tmux ends a row that reaches
// the pane's right edge without a reset and puts it at the head of the next row (measured on 3.5a).
func OnlyGhostText(rows []string, prompt, last int) bool {
	var st cellStyle
	for _, row := range rows[:prompt] {
		st.scan(row, nil)
	}
	first, faint, other := true, false, false
	see := func(r rune, st cellStyle) {
		switch {
		case unicode.IsSpace(r):
			return
		case st.faint:
			faint = true
		case !first || !st.reverse:
			other = true
		}
		first = false
	}
	before, after, _ := strings.Cut(rows[prompt], "❯")
	st.scan(before, nil)
	st.scan(after, see)
	for _, row := range rows[prompt+1 : last+1] {
		st.scan(row, see)
	}
	return faint && !other
}

// cellStyle is the part of a cell's style OnlyGhostText needs.
type cellStyle struct{ faint, reverse bool }

// scan follows the style through row and calls see, when set, for each visible rune.
func (st *cellStyle) scan(row string, see func(rune, cellStyle)) {
	text := func(s string) {
		if see != nil {
			for _, r := range s {
				see(r, *st)
			}
		}
	}
	at := 0
	for _, loc := range AnsiRe.FindAllStringIndex(row, -1) {
		text(row[at:loc[0]])
		st.apply(row[loc[0]:loc[1]])
		at = loc[1]
	}
	text(row[at:])
}

// apply follows one escape sequence; anything but an SGR sequence changes no style.
func (st *cellStyle) apply(seq string) {
	params, ok := strings.CutPrefix(seq, "\x1b[")
	if !ok || !strings.HasSuffix(params, "m") {
		return
	}
	ps := strings.Split(strings.TrimSuffix(params, "m"), ";")
	for i := 0; i < len(ps); i++ {
		switch ps[i] {
		case "", "0":
			*st = cellStyle{}
		case "2":
			st.faint = true
		case "22":
			st.faint = false
		case "7":
			st.reverse = true
		case "27":
			st.reverse = false
		case "38", "48", "58": // a color's own parameters: 38;5;N or 38;2;R;G;B
			if i+1 < len(ps) && ps[i+1] == "2" {
				i += 4
			} else {
				i += 2
			}
		}
	}
}
