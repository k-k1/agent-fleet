package sessionx

// Which line in a kind's source is the create's initial prompt (#6639): the slot's own
// conversation for opencode, the lines after the rollout's end at typing time for codex, the steps
// or rows after the ones already there for agy and cursor.

import (
	"os"
	"path/filepath"
	"strings"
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

// agy and cursor settle delivered from their own transcript, and only from a line that was not
// there before the keys: a resumed conversation that already holds the text stays unknown until the
// new line lands.
func TestAgyAndCursorInitialPromptIsReadFromTheTranscript(t *testing.T) {
	const id = "0199aaaa-0000-7000-8000-0000000006639"
	for _, k := range []struct {
		kind, frame, ends, sids string
		path                    []string
		line                    func(at time.Time) string
	}{
		{kind: session.KindAgy, frame: "agy-idle.txt", ends: "? for shortcuts", sids: "agy-sid",
			path: []string{".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs", "transcript_full.jsonl"},
			line: func(at time.Time) string {
				return `{"step_index":STEP,"type":"USER_INPUT","created_at":"` + at.UTC().Format(time.RFC3339) +
					`","content":"<USER_REQUEST>\nreply OK\n</USER_REQUEST>"}` + "\n"
			}},
		{kind: session.KindCursor, frame: "cursor-idle.txt", ends: "Add a follow-up", sids: "cursor-sid",
			path: []string{".cursor", "projects", "proj", "agent-transcripts", id, id + ".jsonl"},
			line: func(time.Time) string {
				return `{"role":"user","message":{"content":[{"type":"text","text":"<user_query>\nreply OK\n</user_query>"}]}}` + "\n"
			}},
	} {
		for _, tc := range []struct {
			name           string
			resumed, taken bool
			want           string
		}{
			{name: "fresh_taken", taken: true, want: session.InitialPromptDelivered},
			{name: "fresh_not_taken", want: session.InitialPromptUnknown},
			{name: "resumed_taken", resumed: true, taken: true, want: session.InitialPromptDelivered},
			{name: "resumed_not_taken", resumed: true, want: session.InitialPromptUnknown},
		} {
			t.Run(k.kind+"_"+tc.name, func(t *testing.T) {
				p := newBootPane(t, k.kind+"_"+tc.name, "ready", "../../../sessionx/testdata/"+k.frame)
				p.ends = k.ends
				m, ok := session.ReadMeta(p.name)
				if !ok {
					t.Fatal("no meta")
				}
				m.Kind = k.kind
				session.WriteMeta(m)
				p.finishBoot()

				transcript := filepath.Join(append([]string{os.Getenv("HOME")}, k.path...)...)
				if err := os.MkdirAll(filepath.Dir(transcript), 0o755); err != nil {
					t.Fatal(err)
				}
				store := agents.NewSidStore(k.sids)
				uuid := session.UUID(m.Dir, m.Name)
				add := func(step string, at time.Time) {
					f, err := os.OpenFile(transcript, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
					if err != nil {
						t.Error(err)
						return
					}
					defer f.Close()
					if _, err := f.WriteString(strings.ReplaceAll(k.line(at), "STEP", step)); err != nil {
						t.Error(err)
					}
				}
				// cursor's chat id is minted at launch; agy names its conversation on the first prompt.
				if tc.resumed || k.kind == session.KindCursor {
					store.Write(uuid, id)
				}
				// The clock stepped back on a resumed conversation: the old line is stamped after the
				// keys and the new one before them, so only the position can tell them apart.
				stamped := time.Duration(0)
				if tc.resumed {
					stamped = -time.Hour
					add("0", time.Now().Add(time.Hour))
				}

				prev, prevWindow := initialNudgePause, initialSourceWindow
				t.Cleanup(func() { initialNudgePause, initialSourceWindow = prev, prevWindow })
				initialSourceWindow = 200 * time.Millisecond
				initialNudgePause = func() {
					if !tc.taken {
						return
					}
					store.Write(uuid, id)
					add("1", time.Now().Add(stamped))
				}
				if got := typeInitialPrompt(p.name, "reply OK"); got != tc.want {
					t.Fatalf("typeInitialPrompt = %q, want %q", got, tc.want)
				}
			})
		}
	}
}
