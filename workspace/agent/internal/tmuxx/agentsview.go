package tmuxx

import (
	"regexp"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

const (
	// leaveAgentsKeyWait bounds the wait for claude to repaint after one key, and
	// leaveAgentsWait the whole way back: the caller holds the session's terminal lock.
	leaveAgentsKeyWait = 1500 * time.Millisecond
	leaveAgentsWait    = 6 * time.Second
	leaveAgentsPoll    = 50 * time.Millisecond
)

// LeaveAgentsView tries to put a claude pane's input box back on the session's own conversation,
// and reports whether it ended up there. Callers should treat false as "could not get back" and
// give up on sending — failing beats silently misdelivering.
func LeaveAgentsView(name string) bool {
	pane := SessionPaneID(session.TmuxName(name))
	if pane == "" {
		return false
	}
	return leaveAgentsView(agentsPane{
		capture: func() (string, bool) {
			out, err := Output("capture-pane", "-p", "-e", "-t", pane)
			return string(out), err == nil
		},
		press: func(key string) bool { return Run("send-keys", "-t", pane, key) == nil },
		sleep: time.Sleep,
	})
}

// agentsPane is the pane leaveAgentsView works on; tests put a model of claude's rail behind it.
type agentsPane struct {
	capture func() (styled string, ok bool)
	press   func(key string) bool
	sleep   func(time.Duration)
}

// leaveAgentsView walks back one key at a time, choosing each key from the screen the previous one
// left, because where the rail's cursor stands is not fixed: after Enter on an agent claude 2.1.358
// keeps it on that agent's row, and a member may have moved it or gone back to the input box since.
// The keys were measured on 2.1.220 and 2.1.358 (testdata/footers/SOURCE.txt):
//
//   - agents home screen: Esc returns to the conversation;
//   - agent selected, cursor in the input box: ↓ opens the rail with the cursor on main;
//   - cursor on an agent's row: ↑ moves towards main, the first row;
//   - cursor on main: Enter selects it, and then ↑ closes the rail.
//
// Never Esc while an agent is selected: with the cursor in the input box it STOPS that agent.
// Never a key from a screen the last key has not changed: ↑ in the input box recalls a prompt from
// the history. Nothing is pressed while a draft is present: Enter on the rail selects rather than
// sends, but if the view had drifted, sending someone's half-written text would be unrecoverable.
func leaveAgentsView(p agentsPane) bool {
	styled, ok := p.capture()
	if !ok {
		return false
	}
	at := readAgentsScreen(styled)
	for left := leaveAgentsWait; at.away || at.cursor != railNoCursor; {
		key := "Up"
		switch {
		case at.home:
			key = "Escape"
		case at.away && !composerEmpty(styled):
			return false
		case at.away && at.cursor == railNoCursor:
			key = "Down"
		case at.away && at.cursor == 0:
			key = "Enter"
		}
		if left <= 0 || !p.press(key) {
			return !at.away
		}
		next, frame, spent, ok := p.settled(at, min(left, leaveAgentsKeyWait))
		if !ok {
			// With main selected only closing the rail was left, and text typed over an open rail
			// goes to the input box (measured on 2.1.358).
			return !at.away
		}
		at, styled = next, frame
		left -= spent
	}
	return true
}

// settled waits until the screen differs from the one the key was pressed on and reads the same
// twice, so that a capture taken in the middle of a repaint picks no key.
func (p agentsPane) settled(from agentsScreen, wait time.Duration) (at agentsScreen, styled string, spent time.Duration, ok bool) {
	last := from
	for spent < wait {
		p.sleep(leaveAgentsPoll)
		spent += leaveAgentsPoll
		frame, read := p.capture()
		if !read {
			continue
		}
		now := readAgentsScreen(frame)
		if now != from && now == last {
			return now, frame, spent, true
		}
		last = now
	}
	return from, "", spent, false
}

// agentsScreen is what a frame says about the background-agent rail. Two equal values mean that the
// rail has not moved: nothing that ticks on its own (timers, token counts) is part of it.
type agentsScreen struct {
	away   bool   // agentsViewActive: the input box is not the conversation's
	home   bool   // the agents home screen
	cursor int    // the rail row "❯" stands on, 0 being main; railNoCursor when it is on none
	above  string // how many rows are scrolled out above ("↑ 4 more"), "" when none
}

const railNoCursor = -1

// railRowRe matches one row of the rail: the optional cursor and the row's circle. The circle is
// required for a cursor to count, because claude's dialogs mark their choice with "❯" as well, and
// an arrow pressed there would move that choice.
var railRowRe = regexp.MustCompile(`^(\x{276F} |  )[\x{25CF}\x{25EF}\x{25CB}\x{25CC}] `)

var railAboveRe = regexp.MustCompile(`\x{2191} \d+ more\s*$`)

func readAgentsScreen(styled string) agentsScreen {
	_, plain := StyledRows(styled)
	frame := strings.Join(plain, "\n")
	at := agentsScreen{away: agentsViewActive(frame), cursor: railNoCursor}
	tail := afterLastComposerBorder(frame)
	at.home = atAgentsHome(tail)
	n := 0
	for _, row := range strings.Split(tail, "\n") {
		m := railRowRe.FindStringSubmatch(row)
		if m == nil {
			continue
		}
		if m[1] != "  " {
			at.cursor = n
		}
		if n == 0 {
			at.above = strings.TrimSpace(railAboveRe.FindString(row))
		}
		n++
	}
	return at
}

// atAgentsHome reports that the region under the input box is the agents home screen's. The rail's
// rows are left out: they carry the agents' descriptions, which can say anything.
func atAgentsHome(tail string) bool {
	for _, row := range strings.Split(tail, "\n") {
		if strings.Contains(row, "enter to return") && !railRowRe.MatchString(row) {
			return true
		}
	}
	return false
}

// composerRuleRe matches EITHER of the input box's rules. The top one carries the title
// ("───── Sleep then reply DONE ──"), so it is not a pure run like the bottom one —
// composerEmpty needs both to bound the region, hence the looser form. Both start at column 0;
// text typed in the box is indented, so a rule in a draft is not taken for the box's.
var composerRuleRe = regexp.MustCompile(`^\x{2500}{4,}`)

// composerEmpty reports whether the input box holds no draft: the region between its two rules is
// the bare "❯" prompt, or the prompt with claude's ghost text. styled is a capture-pane -e frame;
// without its styles ghost text cannot be told from a draft and counts as one.
func composerEmpty(styled string) bool {
	rows, plain := StyledRows(styled)
	top, bottom := -1, -1
	for i := len(plain) - 1; i >= 0 && top < 0; i-- {
		switch {
		case !composerRuleRe.MatchString(plain[i]):
		case bottom < 0:
			bottom = i
		default:
			top = i
		}
	}
	if top < 0 {
		return false
	}
	empty, prompt := true, -1
	for i := top + 1; i < bottom; i++ {
		t := strings.TrimSpace(plain[i])
		if prompt < 0 && strings.HasPrefix(t, "\u276f") {
			prompt = i
		}
		empty = empty && (t == "" || t == "\u276f")
	}
	return empty || prompt == top+1 && OnlyGhostText(rows, prompt, bottom-1)
}
