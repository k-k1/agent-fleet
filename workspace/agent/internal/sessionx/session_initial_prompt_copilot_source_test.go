package sessionx

// A Copilot create's initial prompt is looked for in events.jsonl by its own text: the launch
// nudge is held back once the file holds it, and the delivery settles from it, while a user line
// that is some other text (a member typing in the same composer) counts for neither (#6490).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/copilot"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// copilotUserMessage appends a user.message line stamped now to the session's events.jsonl.
func copilotUserMessage(t *testing.T, m session.Meta, content string) {
	t.Helper()
	line, err := json.Marshal(map[string]any{
		"type": "user.message", "timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"data": map[string]any{"content": content},
	})
	if err != nil {
		t.Fatal(err)
	}
	appendEvents(t, m, string(line))
}

// nudgedPane is a copilot pane that takes the launch prompt (a turn on screen after the first
// Enter) and, once the nudge pause begins, shows the same text in the composer again: what a
// swallowed Enter looks like, and also what a member's later paste of the same text looks like.
// during runs at that moment, for what the events file holds.
func nudgedPane(t *testing.T, name string, during func(m session.Meta)) (*heldPane, session.Meta) {
	t.Helper()
	empty, running := startupFrame(t, "erased-after-refusal"), startupFrame(t, "taken-after-refusal")
	// The held frame without the startup refusal row, which would keep any nudge back by itself.
	var again []string
	for _, l := range strings.Split(startupFrame(t, "held"), "\n") {
		if !strings.Contains(l, "still loading") {
			again = append(again, l)
		}
	}
	draft := strings.Join(again, "\n")
	later := false
	p := newHeldPane(t, name, func(keys string) string {
		switch {
		case later:
			return draft
		case strings.Contains(keys, keyEnter):
			return running
		}
		return empty
	})
	t.Setenv("COPILOT_HOME", filepath.Join(t.TempDir(), ".copilot"))
	m, _ := session.ReadMeta(p.name)
	if _, err := AgentOf(session.KindCopilot).BuildLaunch(m, agents.LaunchOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(copilot.EventsPath(copilot.SessionID(m))), 0o700); err != nil {
		t.Fatal(err)
	}
	appendEvents(t, m, `{"type":"session.start"}`)
	prev, prevWindow := initialNudgePause, initialSourceWindow
	t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
	initialSourceWindow = 200 * time.Millisecond
	initialNudgePause = func() {
		later = true
		during(m)
	}
	return p, m
}

func TestCopilotLaunchNudgeFollowsTheSourceOwnText(t *testing.T) {
	for _, c := range []struct {
		name       string
		during     func(t *testing.T, m session.Meta)
		wantEnters int
		wantState  string
	}{
		// The prompt is in the file: the draft on screen is not the launch prompt's.
		{"prompt taken", func(t *testing.T, m session.Meta) { copilotUserMessage(t, m, heldPrompt) }, 1, session.InitialPromptDelivered},
		// Nothing there: the Enter may have been swallowed, so it is pressed again.
		{"nothing taken", func(*testing.T, session.Meta) {}, 2, session.InitialPromptUnknown},
		// Another input in the file is not the prompt: still nudged, and not delivered by it.
		{"another input", func(t *testing.T, m session.Meta) { copilotUserMessage(t, m, "somebody else's words") }, 2, session.InitialPromptUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, _ := nudgedPane(t, "copilot-nudge-"+strings.ReplaceAll(c.name, " ", "-"), func(m session.Meta) { c.during(t, m) })
			if got := typeInitialPrompt(p.name, heldPrompt); got != c.wantState {
				t.Errorf("typeInitialPrompt = %q, want %q", got, c.wantState)
			}
			if got := strings.Count(p.keys(), keyEnter); got != c.wantEnters {
				t.Errorf("%d Enters, want %d", got, c.wantEnters)
			}
		})
	}
}
