package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func userLine(ts time.Time, kind, text string) string {
	stamp := `"timestamp":"` + ts.UTC().Format(time.RFC3339Nano) + `",`
	if kind == "event" {
		return `{` + stamp + `"type":"event_msg","payload":{"type":"user_message","message":"` + text + `"}}` + "\n"
	}
	return `{` + stamp + `"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}}` + "\n"
}

func otherLine(ts time.Time, payload string) string {
	return `{"timestamp":"` + ts.UTC().Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"` + payload + `"}}` + "\n"
}

func TestPromptSeenSince(t *testing.T) {
	typed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	const prompt = "reply OK\nthen stop"
	bigOutput := `{"type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", 600<<10) + `"}}` + "\n"
	for _, tc := range []struct {
		name         string
		rollout      string // "" = no file
		prompt       string // "" = the default one
		remember     bool
		wantSeen, ok bool
	}{
		{name: "event row after the keys", remember: true, wantSeen: true, ok: true,
			rollout: otherLine(typed.Add(time.Second), "task_started") + userLine(typed.Add(time.Second), "event", "reply OK then stop")},
		{name: "response row after the keys", remember: true, wantSeen: true, ok: true,
			rollout: userLine(typed.Add(time.Second), "item", "reply OK\\nthen stop")},
		// The prompt's own line is before ~1.2 MiB of tool output: more than the 256 KiB tail an earlier
		// version read, and inside the window this one reads.
		{name: "huge output after it", remember: true, wantSeen: true, ok: true,
			rollout: userLine(typed.Add(time.Second), "event", "reply OK then stop") + bigOutput + bigOutput},
		{name: "a longer input that contains the prompt", remember: true, ok: true,
			rollout: userLine(typed.Add(time.Second), "event", "Do not reply OK then stop, please")},
		{name: "only injected context quotes the prompt", remember: true, ok: true,
			rollout: userLine(typed.Add(time.Second), "item", "<environment_context>reply OK then stop</environment_context>")},
		{name: "context then the prompt", remember: true, wantSeen: true, ok: true,
			rollout: userLine(typed.Add(time.Second), "item", "<environment_context>cwd</environment_context>\\n\\nreply OK\\nthen stop")},
		{name: "a prompt that starts like the AGENTS.md heading", remember: true, wantSeen: true, ok: true, prompt: "# AGENTS.md instructions\n\nPlease review this file.",
			rollout: userLine(typed.Add(time.Second), "item", "# AGENTS.md instructions\\n\\nPlease review this file.")},
		{name: "the injected AGENTS.md block alone", remember: true, ok: true, prompt: "# AGENTS.md instructions\n\nPlease review this file.",
			rollout: userLine(typed.Add(time.Second), "item", "# AGENTS.md instructions for /w\\n\\n<INSTRUCTIONS>Please review this file.</INSTRUCTIONS>")},
		{name: "a prompt that quotes the tag after the heading", remember: true, wantSeen: true, ok: true, prompt: "# AGENTS.md instructions\n\nPlease explain <INSTRUCTIONS>sample</INSTRUCTIONS>.",
			rollout: userLine(typed.Add(time.Second), "item", "# AGENTS.md instructions\\n\\nPlease explain <INSTRUCTIONS>sample</INSTRUCTIONS>.")},
		{name: "the injected block then the prompt", remember: true, wantSeen: true, ok: true, prompt: "Please review this file.",
			rollout: userLine(typed.Add(time.Second), "item", "# AGENTS.md instructions for /w\\n\\n<INSTRUCTIONS>policy</INSTRUCTIONS>\\n\\nPlease review this file.")},
		{name: "an unclosed wrapper is the user's text", remember: true, wantSeen: true, ok: true, prompt: "<environment_context>look",
			rollout: userLine(typed.Add(time.Second), "item", "<environment_context>look")},
		{name: "somebody else's question", remember: true, ok: true,
			rollout: otherLine(typed.Add(time.Second), "task_started") + userLine(typed.Add(time.Second), "event", "what is the time")},
		{name: "the same text from before the keys", remember: true, ok: true,
			rollout: userLine(typed.Add(-time.Minute), "event", "reply OK then stop")},
		{name: "a turn that is not a message", remember: true, ok: true,
			rollout: otherLine(typed.Add(time.Second), "task_started")},
		{name: "session id not known yet", rollout: userLine(typed.Add(time.Second), "event", "reply OK then stop")},
		{name: "rollout not written yet", remember: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			m := session.Meta{Name: "cx-" + strings.ReplaceAll(tc.name, " ", "-"), Dir: home, Kind: session.KindCodex}
			id := "0199aaaa-0000-7000-8000-" + strings.ReplaceAll(strings.ReplaceAll(tc.name, " ", ""), "'", "")
			if tc.remember {
				RememberSid(session.UUID(m.Dir, m.Name), id)
			}
			if tc.rollout != "" {
				dir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-20T10-00-00-"+id+".jsonl"), []byte(tc.rollout), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want := prompt
			if tc.prompt != "" {
				want = tc.prompt
			}
			seen, known := PromptSeenSince(m, typed, want)
			if seen != tc.wantSeen || known != tc.ok {
				t.Fatalf("seen=%v known=%v, want seen=%v known=%v", seen, known, tc.wantSeen, tc.ok)
			}
		})
	}
}
