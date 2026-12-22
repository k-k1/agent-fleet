package sessionx

// Which line in a kind's source is the create's initial prompt (#6639): the slot's own
// conversation for opencode, the lines after the rollout's end at typing time for codex.

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The same text typed into another conversation of the directory must not call a swallowed launch
// prompt delivered.
func TestOpencodeInitialPromptIsHeldToItsConversation(t *testing.T) {
	_, m, uuid, db := ocSession(t, "oc_initial_conv")
	agents.NewSidStore("opencode-sid").Write(uuid, "ses_slot")
	prev, prevWindow := initialNudgePause, initialSourceWindow
	t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
	initialSourceWindow = 200 * time.Millisecond
	initialNudgePause = func() { ocAccept(t, db, m.CWD(), "reply OK") } // lands in ses_1

	if got := typeInitialPrompt(m.Name, "reply OK"); got != session.InitialPromptUnknown {
		t.Fatalf("typeInitialPrompt = %q, want unknown", got)
	}
}

// A resumed codex rollout is read from where it ended before the keys, so a clock that stepped
// back neither passes an older line of the same text off as this prompt nor hides this one's line.
func TestCodexInitialPromptIsReadFromTheRolloutsEndBeforeTheKeys(t *testing.T) {
	line := func(at time.Time) string {
		return `{"timestamp":"` + at.UTC().Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"user_message","message":"reply OK"}}` + "\n"
	}
	for _, tc := range []struct {
		name string
		old  time.Duration // the existing line's stamp, from now
		new  time.Duration // the appended line's, 0 = none is appended
		want string
	}{
		{name: "only_an_older_line", old: time.Hour, want: session.InitialPromptUnknown},
		{name: "new_line_stamped_back", old: -2 * time.Hour, new: -time.Hour, want: session.InitialPromptDelivered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newBootPane(t, "cx_mark_"+tc.name, "ready", "../../codex/testdata/pane-idle.txt")
			p.ends = "Ask Codex to do anything"
			m, ok := session.ReadMeta(p.name)
			if !ok {
				t.Fatal("no meta")
			}
			m.Kind = session.KindCodex
			session.WriteMeta(m)
			p.finishBoot()

			const id = "0199aaaa-0000-7000-8000-00000000c0de"
			codex.RememberSid(session.UUID(m.Dir, m.Name), id)
			dir := filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "2026", "12", "20")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			rollout := filepath.Join(dir, "rollout-2026-12-20T10-00-00-"+id+".jsonl")
			if err := os.WriteFile(rollout, []byte(line(time.Now().Add(tc.old))), 0o644); err != nil {
				t.Fatal(err)
			}

			prev, prevWindow := initialNudgePause, initialSourceWindow
			t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
			initialSourceWindow = 200 * time.Millisecond
			initialNudgePause = func() {
				if tc.new == 0 {
					return
				}
				f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Error(err)
					return
				}
				defer f.Close()
				if _, err := f.WriteString(line(time.Now().Add(tc.new))); err != nil {
					t.Error(err)
				}
			}
			if got := typeInitialPrompt(p.name, "reply OK"); got != tc.want {
				t.Fatalf("typeInitialPrompt = %q, want %q", got, tc.want)
			}
		})
	}
}
