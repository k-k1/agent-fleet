package tmuxx

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestComposerEmpty pins the precondition of the way back to the main conversation: a draft in the
// input box must block it, and claude's own placeholder must not. The bare prompt is "❯" followed by
// a NON-BREAKING space (U+00A0) — a real capture, and the reason the check trims Unicode space
// rather than ASCII blanks.
func TestComposerEmpty(t *testing.T) {
	for name, want := range map[string]bool{
		"agents_rail_agent_selected.txt":              true,
		"agents_rail_main_selected.txt":               true,
		"idle_bypass_hint.txt":                        true,
		"agents_rail_placeholder_cursor_on_agent.txt": true,
		"agents_rail_placeholder_cursor_in_box.txt":   true, // the cursor's cell is not faint
		"agents_rail_scrolled_narrow.txt":             true,
		"agents_rail_back_on_main.txt":                true,
		"agents_rail_draft.txt":                       false,
		"modal_plan_approval.txt":                     false,
	} {
		if got := composerEmpty(readFrame(t, name)); got != want {
			t.Errorf("composerEmpty(%s) = %v, want %v", name, got, want)
		}
	}

	const rule = "────────────────────────"
	for name, c := range map[string]struct {
		box  string
		want bool
	}{
		"plain draft":                      {"❯ DRAFT", false},
		"the placeholder's words, typed":   {"❯ Message @general-purpose…", false},
		"a draft with a faint tail":        {"❯ /re\x1b[2mview\x1b[0m", false},
		"a second row typed":               {"❯ \x1b[2mMessage\x1b[0m\n  more", false},
		"a rule typed as the last row":     {"❯ half a thought\n  ────────", false},
		"a placeholder over two rows":      {"❯ \x1b[2mMessage @a-long-\n  agent-name…\x1b[0m", true},
		"blank rows under the bare prompt": {"❯ \n", true},
	} {
		if got := composerEmpty(rule + "\n" + c.box + "\n" + rule + "\n\n  ◯ main"); got != c.want {
			t.Errorf("%s: composerEmpty = %v, want %v", name, got, c.want)
		}
	}
	if composerEmpty("no box here") {
		t.Error("composerEmpty = true without an input box")
	}
}

func TestReadAgentsScreen(t *testing.T) {
	for name, want := range map[string]agentsScreen{
		"agents_rail_navigating_agent.txt":            {away: true, rail: true, cursor: 1},
		"agents_rail_agent_selected.txt":              {away: true, rail: true, cursor: railNoCursor},
		"agents_rail_navigating_main.txt":             {main: true, rail: true, cursor: 0},
		"agents_rail_main_selected.txt":               {main: true, rail: true, cursor: railNoCursor},
		"agents_home_screen.txt":                      {away: true, home: true, cursor: railNoCursor},
		"agents_rail_placeholder_cursor_on_agent.txt": {away: true, rail: true, cursor: 1},
		"agents_rail_placeholder_cursor_on_main.txt":  {away: true, rail: true, cursor: 0},
		"agents_rail_placeholder_cursor_in_box.txt":   {away: true, rail: true, cursor: railNoCursor},
		"agents_rail_scrolled.txt":                    {away: true, rail: true, cursor: 5, above: "↑ 4 more"},
		"agents_rail_scrolled_narrow.txt":             {away: true, rail: true, cursor: 5, above: "↑ 4 more"},
		"agents_rail_back_on_main.txt":                {main: true, rail: true, cursor: 0},
		"idle_bypass_hint.txt":                        {main: true, cursor: railNoCursor},
		// "❯" marks the choice in a dialog too: an arrow there would move the choice.
		"modal_plan_approval.txt": {cursor: railNoCursor},
		"modal_folder_trust.txt":  {cursor: railNoCursor},
		"modal_rate_limit.txt":    {cursor: railNoCursor},
	} {
		if got := readAgentsScreen(readFrame(t, name)); got != want {
			t.Errorf("readAgentsScreen(%s) = %+v, want %+v", name, got, want)
		}
	}
	// An agent's description is text anyone wrote. Read as the home screen it would send Esc,
	// which stops an agent.
	described := strings.Replace(readFrame(t, "agents_rail_placeholder_cursor_in_box.txt"), "sleeper\x1b[0m  ", "enter to return\x1b[0m  ", 1)
	if !strings.Contains(described, "enter to return") {
		t.Fatal("the fixture's agent row has changed; the replacement did not apply")
	}
	if got := readAgentsScreen(described); got.home || !got.away {
		t.Errorf("a description that says %q read as %+v", "enter to return", got)
	}
}

// The recorded boxes, not the model's: what stands between "❯" and the text is part of the check.
func TestConversationBox(t *testing.T) {
	for name, want := range map[string]bool{
		"agents_rail_placeholder_cursor_on_agent.txt": false,
		"agents_rail_placeholder_cursor_in_box.txt":   false,
		"agents_rail_scrolled_narrow.txt":             false,
		"agents_rail_draft.txt":                       false,
		"agents_rail_back_on_main.txt":                true,
		"idle_bypass_hint.txt":                        true,
		"modal_folder_trust.txt":                      false,
	} {
		if got := conversationBox(readFrame(t, name)); got != want {
			t.Errorf("conversationBox(%s) = %v, want %v", name, got, want)
		}
	}
}

// railModel answers keys the way claude's rail was measured to (testdata/footers/SOURCE.txt).
type railModel struct {
	agents    int
	bound     int // the selected row, 0 being main
	cursor    int // the rail's cursor, railNoCursor while it is in the input box
	draft     string
	home      bool
	dead      bool // ignores every key
	lag       int  // captures that still show the old screen after a key
	torn      int  // captures after a key, and at the start, that miss the lower part of the screen
	tornAt    int  // how many rows such a capture has
	stale     string
	pending   int
	tearing   int
	pressed   []string
	accident  string
	lostAfter int // every capture after that many keys is torn
	lostAt    int // how many rows of the screen such a capture has
	slept     time.Duration
	failRead  bool
}

func (m *railModel) press(key string) bool {
	m.pressed = append(m.pressed, key)
	m.stale, m.pending, m.tearing = m.render(), m.lag, m.torn
	if m.dead {
		return true
	}
	switch {
	case key == "Escape" && m.home:
		m.home = false
	case key == "Escape" && m.cursor == railNoCursor && m.bound > 0:
		m.accident = "stopped the agent"
	case key == "Escape":
		m.cursor = railNoCursor
	case m.cursor == railNoCursor && key == "Down":
		m.cursor = 0
	case m.cursor == railNoCursor && key == "Up":
		m.accident = "recalled a prompt from the history"
	case m.cursor == railNoCursor && key == "Enter" && m.draft != "":
		m.accident = "sent the draft"
	case key == "Down":
		m.cursor = min(m.cursor+1, m.agents)
	case key == "Up":
		m.cursor-- // from main (0) to the input box
	case key == "Enter":
		m.bound = m.cursor
	}
	return true
}

func (m *railModel) capture() (string, bool) {
	if m.failRead {
		return "", false
	}
	if m.pending > 0 {
		m.pending--
		return m.stale, true
	}
	if m.lostAfter > 0 && len(m.pressed) >= m.lostAfter {
		return strings.Join(strings.Split(m.render(), "\n")[:m.lostAt], "\n"), true
	}
	if m.tearing > 0 {
		m.tearing--
		return strings.Join(strings.Split(m.render(), "\n")[:m.tornAt], "\n"), true
	}
	return m.render(), true
}

// render draws five agent rows at most, as claude does, with the rest counted.
func (m *railModel) render() string {
	const rule = "────────────────────────"
	box := "❯\u00a0" + m.draft
	if m.bound > 0 && m.draft == "" {
		box = "❯\u00a0\x1b[2mMessage @general-purpose…\x1b[0m"
	}
	if m.home {
		return rule + "\n❯ \x1b[2mdescribe a task for a new session\x1b[0m\n" + rule + "\n  bypass permissions · enter to return"
	}
	row := func(i int, name string) string {
		mark, circle := "  ", "◯"
		if i == m.cursor {
			mark = "\x1b[38;5;153m❯\x1b[39m "
		}
		if i == m.bound {
			circle = "●"
		}
		return mark + circle + " " + name
	}
	above := max(0, max(m.cursor, m.bound)-5)
	if m.cursor > 0 {
		above = max(0, m.cursor-5)
	}
	head := row(0, "main")
	if above > 0 {
		head += fmt.Sprintf("     ↑ %d more", above)
	}
	rows := []string{rule, box, rule, "  ⏵⏵ bypass permissions on (shift+tab to cycle)"}
	if m.agents == 0 {
		return strings.Join(rows, "\n")
	}
	rows = append(rows, "", head)
	for i := above + 1; i <= min(m.agents, above+5); i++ {
		rows = append(rows, row(i, "general-purpose  sleeper"))
	}
	return strings.Join(rows, "\n")
}

func TestLeaveAgentsView(t *testing.T) {
	for name, c := range map[string]struct {
		pane railModel
		want bool
		keys []string
	}{
		"the member just pressed Enter on the agent": {
			pane: railModel{agents: 1, bound: 1, cursor: 1}, want: true, keys: []string{"Up", "Enter", "Up"}},
		"the cursor is back in the input box": {
			pane: railModel{agents: 1, bound: 1, cursor: railNoCursor}, want: true, keys: []string{"Down", "Enter", "Up"}},
		"the cursor is already on main": {
			pane: railModel{agents: 2, bound: 2, cursor: 0}, want: true, keys: []string{"Enter", "Up"}},
		"main is selected and the rail is open": {
			pane: railModel{agents: 2, cursor: 1}, want: true, keys: []string{"Up", "Up"}},
		"a slow repaint": {
			pane: railModel{agents: 1, bound: 1, cursor: 1, lag: 5}, want: true, keys: []string{"Up", "Enter", "Up"}},
		"captures without the box's lower rule": {
			pane: railModel{agents: 1, bound: 1, cursor: 1, torn: 4, tornAt: 2}, want: true, keys: []string{"Up", "Enter", "Up"}},
		"captures without the rail": {
			pane: railModel{agents: 1, bound: 1, cursor: 1, torn: 4, tornAt: 4}, want: true, keys: []string{"Up", "Enter", "Up"}},
		"a pane that never shows the whole box": {
			pane: railModel{agents: 1, bound: 1, cursor: 1, torn: 1000, tornAt: 2}},
		"the screen is lost after the first key": {
			pane: railModel{agents: 1, bound: 1, cursor: 1, lostAfter: 1}, keys: []string{"Up"}},
		"a rail scrolled past its first rows": {
			pane: railModel{agents: 14, bound: 9, cursor: 9}, want: true,
			keys: append(slices.Repeat([]string{"Up"}, 9), "Enter", "Up")},
		"the home screen":  {pane: railModel{agents: 1, cursor: railNoCursor, home: true}, want: true, keys: []string{"Escape"}},
		"nothing to leave": {pane: railModel{agents: 1, cursor: railNoCursor}, want: true},
		"the last agent has ended and the rail is gone": {pane: railModel{cursor: railNoCursor}},
		"the rail never comes": {
			pane: railModel{agents: 1, bound: 1, cursor: 1, torn: 1000, tornAt: 4}},
		"the rail stays away after a key": {
			pane: railModel{agents: 1, bound: 1, cursor: 1, lostAfter: 1, lostAt: 4}, keys: []string{"Up"}},
		"the home screen over a conversation without agents": {
			pane: railModel{cursor: railNoCursor, home: true}, want: true, keys: []string{"Escape"}},
		"the home screen over a selected agent whose rail never comes": {
			pane: railModel{agents: 1, bound: 1, cursor: railNoCursor, home: true, lostAfter: 1, lostAt: 4},
			keys: []string{"Escape"}},
		"the home screen over a draft without a rail": {
			pane: railModel{cursor: railNoCursor, home: true, draft: "half a thought"}, keys: []string{"Escape"}},
		"the home screen over a selected agent": {
			pane: railModel{agents: 1, bound: 1, cursor: railNoCursor, home: true, torn: 5, tornAt: 4}, want: true,
			keys: []string{"Escape", "Down", "Enter", "Up"}},
		"a draft to the agent":             {pane: railModel{agents: 1, bound: 1, cursor: 1, draft: "half a thought"}},
		"a pane that ignores keys":         {pane: railModel{agents: 1, bound: 1, cursor: 1, dead: true}, keys: []string{"Up"}},
		"only closing the rail is ignored": {pane: railModel{agents: 1, cursor: 0, dead: true}, want: true, keys: []string{"Up"}},
		"a rail too long to walk in time": {
			pane: railModel{agents: 90, bound: 90, cursor: 90}, keys: slices.Repeat([]string{"Up"}, 60)},
		"an unreadable pane": {pane: railModel{agents: 1, bound: 1, failRead: true}},
	} {
		t.Run(name, func(t *testing.T) {
			m := c.pane
			m.tearing = m.torn
			got := leaveAgentsView(agentsPane{capture: m.capture, press: m.press, sleep: func(d time.Duration) { m.slept += d }})
			if got != c.want {
				t.Errorf("leaveAgentsView = %v, want %v", got, c.want)
			}
			if !slices.Equal(m.pressed, c.keys) {
				t.Errorf("pressed %q, want %q", m.pressed, c.keys)
			}
			if m.accident != "" {
				t.Errorf("the keys %q %s", m.pressed, m.accident)
			}
			if got && (m.bound != 0 || m.home) {
				t.Error("reported the main conversation while the input box is still bound elsewhere")
			}
			if m.slept > leaveAgentsWait+leaveAgentsKeyWait {
				t.Errorf("held the terminal for %v", m.slept)
			}
		})
	}
}
