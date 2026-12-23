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
		{name: "a heading line that only starts like the injected one", remember: true, wantSeen: true, ok: true,
			prompt:  "# AGENTS.md instructions example\n\n<INSTRUCTIONS>sample</INSTRUCTIONS>\n\nExplain it.",
			rollout: userLine(typed.Add(time.Second), "item", "# AGENTS.md instructions example\\n\\n<INSTRUCTIONS>sample</INSTRUCTIONS>\\n\\nExplain it.")},
		{name: "the bare heading with its block then the prompt", remember: true, wantSeen: true, ok: true, prompt: "Please review this file.",
			rollout: userLine(typed.Add(time.Second), "item", "# AGENTS.md instructions\\n\\n<INSTRUCTIONS>policy</INSTRUCTIONS>\\n\\nPlease review this file.")},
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
			seen, known := PromptSeenSince(m, typed, "", want)
			if seen != tc.wantSeen || known != tc.ok {
				t.Fatalf("seen=%v known=%v, want seen=%v known=%v", seen, known, tc.wantSeen, tc.ok)
			}
		})
	}
}

// A mark reads what was appended after it, whatever the lines' clock says; a mark that is not this
// rollout's falls back to the time bound.
func TestPromptSeenSinceFromAMark(t *testing.T) {
	typed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	home := t.TempDir()
	t.Setenv("HOME", home)
	m := session.Meta{Name: "cx-mark", Dir: home, Kind: session.KindCodex}
	const id = "0199aaaa-0000-7000-8000-00000000abcd"
	if _, ok := PromptMark(m); ok {
		t.Fatal("a mark without a session id")
	}
	RememberSid(session.UUID(m.Dir, m.Name), id)
	if _, ok := PromptMark(m); ok {
		t.Fatal("a mark without a rollout")
	}
	dir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-20T10-00-00-"+id+".jsonl")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// An older line that the clock places after the keys.
	old := userLine(typed.Add(time.Hour), "event", "reply OK")
	write(old)
	mark, ok := PromptMark(m)
	if !ok {
		t.Fatal("no mark")
	}
	check := func(mark string, want bool) {
		t.Helper()
		seen, known := PromptSeenSince(m, typed, mark, "reply OK")
		if seen != want || !known {
			t.Fatalf("seen=%v known=%v, want seen=%v", seen, known, want)
		}
	}
	check(mark, false)
	check("", true) // control: without the mark the older line passes

	// The prompt's own line, stamped before the keys by a clock that stepped back.
	write(old + userLine(typed.Add(-time.Hour), "event", "reply OK"))
	check(mark, true)
	check("", true)
	write(userLine(typed.Add(-2*time.Hour), "event", "x") + userLine(typed.Add(-time.Hour), "event", "reply OK"))
	// Another file under the same name (its first bytes differ): the mark says nothing.
	check(mark, false)
	// The mark of another session id says nothing either.
	_, fileMark, _ := strings.Cut(mark, "/")
	write(old + userLine(typed.Add(-time.Hour), "event", "reply OK"))
	check("0199bbbb-other/"+fileMark, true) // the older line passes by time, as without a mark
	write(old)
	check("0199bbbb-other/"+fileMark, true)
}

// A rollout cut shorter than the mark, under the same first bytes, is not read from the mark; and
// a Managed session takes none.
func TestPromptMarkThatNoLongerApplies(t *testing.T) {
	typed := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	home := t.TempDir()
	t.Setenv("HOME", home)
	m := session.Meta{Name: "cx-cut", Dir: home, Kind: session.KindCodex}
	const id = "0199aaaa-0000-7000-8000-00000000cccc"
	RememberSid(session.UUID(m.Dir, m.Name), id)
	dir := filepath.Join(home, ".codex", "sessions", "2026", "12", "20")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-12-20T10-00-00-"+id+".jsonl")
	old := userLine(typed.Add(time.Hour), "event", "reply OK")
	// Longer than the fingerprinted prefix, so that cutting it keeps the prefix.
	if err := os.WriteFile(path, []byte(old+strings.Repeat(otherLine(typed, "task_started"), 8)), 0o644); err != nil {
		t.Fatal(err)
	}
	mark, ok := PromptMark(m)
	if !ok {
		t.Fatal("no mark")
	}
	if seen, _ := PromptSeenSince(m, typed, mark, "reply OK"); seen {
		t.Fatal("control: the older line passed with the mark")
	}
	if err := os.WriteFile(path, []byte(old+strings.Repeat(otherLine(typed, "task_started"), 4)), 0o644); err != nil {
		t.Fatal(err)
	}
	if seen, known := PromptSeenSince(m, typed, mark, "reply OK"); !seen || !known {
		t.Fatalf("seen=%v known=%v, want the time bound to decide", seen, known)
	}
	managed := m
	managed.Driver = session.DriverManaged
	if _, ok := PromptMark(managed); ok {
		t.Fatal("a mark for a Managed session")
	}
}
