package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFinalAnswer(t *testing.T) {
	const (
		interrupted = `{"type":"user","timestamp":"2026-12-02T13:26:00.000Z","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`
		apiError    = `{"type":"assistant","isApiErrorMessage":true,"timestamp":"2026-12-02T13:26:00.000Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"API Error: 500"}]}}`
		onTheWay    = `{"type":"assistant","timestamp":"2026-12-02T13:24:00.000Z","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"text","text":"Let me look."}]}}`
		silent      = `{"type":"assistant","timestamp":"2026-12-02T13:24:00.000Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"x"}]}}`
		sideAnswer  = `{"type":"assistant","isSidechain":true,"timestamp":"2026-12-02T13:26:00.000Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"subagent"}]}}`
	)
	m, _, write := wrapUpHome(t, "sfinal")
	const (
		stop      = `{"type":"system","subtype":"stop_hook_summary","timestamp":"2026-12-02T14:15:58.900Z"}`
		blocked   = `{"type":"attachment","timestamp":"2026-12-02T14:15:58.800Z","attachment":{"type":"hook_blocking_error","hookEvent":"Stop"}}`
		compacted = `{"type":"user","isCompactSummary":true,"timestamp":"2026-12-02T14:20:00.000Z","message":{"role":"user","content":"This session is being continued"}}`
		caveat    = `{"type":"user","isMeta":true,"timestamp":"2026-12-02T14:20:00.000Z","message":{"role":"user","content":"<local-command-caveat>Caveat</local-command-caveat>"}}`
		modelCmd  = `{"type":"user","timestamp":"2026-12-02T14:20:00.000Z","message":{"role":"user","content":"<command-name>/model</command-name>"}}`
		modelOut  = `{"type":"user","timestamp":"2026-12-02T14:20:00.000Z","message":{"role":"user","content":"<local-command-stdout>Set model</local-command-stdout>"}}`
		promptCmd = `{"type":"user","timestamp":"2026-12-02T14:20:00.000Z","message":{"role":"user","content":"<command-name>/scout</command-name>"}}`
	)
	long := strings.Repeat(wuToolUse+"\n"+wuToolResult+"\n", transcriptTailWindow/(len(wuToolUse)+len(wuToolResult))+1)
	if _, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Error("a session without a transcript was read")
	}
	for _, c := range []struct {
		name  string
		lines []string
		text  string
		ok    bool
	}{
		{"completed", []string{wuPrompt, onTheWay, wuToolResult, wuNextEnd, stop, wuTitle}, "done", true},
		{"a subagent's end after it", []string{wuPrompt, wuNextEnd, stop, sideAnswer}, "done", true},
		{"compacted by hand after it", []string{wuPrompt, wuNextEnd, stop, compacted, modelCmd, modelOut}, "done", true},
		{"a local command after it", []string{wuPrompt, wuNextEnd, stop, caveat, modelCmd, modelOut}, "done", true},
		{"a prompt that quotes a command's output", []string{wuPrompt, wuNextEnd, stop, modelOut}, "", true},
		{"compacted inside a wrapped-up turn", []string{wuPrompt, wuGrace, compacted, wuNextEnd, stop}, "", true},
		{"a broken line where a hook may have blocked", []string{wuPrompt, wuGrace, wuEnd, `{"type":"attachment","attach`, wuSummary, wuNextEnd, stop}, "", false},
		{"longer than the tail window", []string{wuPrompt, long, wuNextEnd, stop}, "done", true},
		{"the Stop hooks still run", []string{wuPrompt, wuNextEnd}, "", true},
		{"a hook sent the turn on", []string{wuPrompt, wuNextEnd, blocked, stop}, "", true},
		{"still running", []string{wuPrompt, wuNextEnd, stop, wuNextPrompt, onTheWay}, "", true},
		{"the next prompt is in", []string{wuPrompt, wuNextEnd, stop, wuNextPrompt}, "", true},
		{"a prompt command starts a turn", []string{wuPrompt, wuNextEnd, stop, promptCmd}, "", true},
		{"a queued prompt was taken up", []string{wuPrompt, wuNextEnd, stop, wuQueued}, "", true},
		{"interrupted", []string{wuPrompt, onTheWay, interrupted}, "", true},
		{"failed", []string{wuPrompt, wuNextEnd, stop, wuNextPrompt, apiError, stop}, "", true},
		{"wrapped up at the usage limit", []string{wuPrompt, wuToolUse, wuToolResult, wuGrace, wuNextEnd, stop}, "", true},
		{"wrapped up, the note outside the tail window", []string{wuPrompt, wuGrace, long, wuNextEnd, stop}, "", true},
		{"a broken line inside the turn", []string{wuPrompt, `{"type":"user","usageLimitNo`, wuNextEnd, stop}, "", false},
		{"ended without a text", []string{wuPrompt, silent, stop}, "", true},
		{"a half-written line after the end", []string{wuPrompt, wuNextEnd, stop, `{"type":"user","mess`}, "", false},
	} {
		write(c.lines...)
		ans, ok := (agentImpl{}).FinalAnswer(m)
		if ans.Text != c.text || ok != c.ok {
			t.Errorf("%s: %q, %v; want %q, %v", c.name, ans.Text, ok, c.text, c.ok)
		}
		if want, _ := time.Parse(time.RFC3339Nano, "2026-12-02T14:15:58.407Z"); c.text != "" && !ans.At.Equal(want) {
			t.Errorf("%s: at %v", c.name, ans.At)
		}
	}
}

// The newest log decides, even when its window does not show how the turn stands.
func TestFinalAnswerDoesNotFallBackToAnOlderLog(t *testing.T) {
	const stop = `{"type":"system","subtype":"stop_hook_summary","timestamp":"2026-12-02T14:15:58.900Z"}`
	for name, tail := range map[string]string{
		"one huge record":     `{"type":"user","message":{"content":"` + strings.Repeat("x", finalAnswerWindow) + `"}}`,
		"only bookkeeping":    strings.Repeat(wuTitle+"\n", finalAnswerWindow/len(wuTitle)+1),
		"a half-written line": `{"type":"user","mess`,
	} {
		t.Run(name, func(t *testing.T) {
			m, sid, write := wrapUpHome(t, "sfinal")
			// Both are there before the first read: the search for a session's logs is memoized.
			older := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "-older", sid+".jsonl")
			if err := os.MkdirAll(filepath.Dir(older), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(older, []byte(wuNextEnd+"\n"+stop+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(older, time.Time{}, time.Now().Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			write(wuPrompt, wuNextEnd, stop, wuNextPrompt, tail)
			if n := len(jsonlByMtime(sid)); n != 2 {
				t.Fatalf("found %d logs, want 2", n)
			}
			if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
				t.Errorf("answered from what it could not read: %+v", ans)
			}
		})
	}
}

// The log that decides is the one claude writes now: neither a newer one that cannot be read nor a
// conversation it moved on to without a log lets an earlier one answer.
func TestFinalAnswerNeedsTheLiveLog(t *testing.T) {
	const stop = `{"type":"system","subtype":"stop_hook_summary","timestamp":"2026-12-02T14:15:58.900Z"}`
	m, sid, write := wrapUpHome(t, "smoved")
	write(wuPrompt, wuNextEnd, stop)
	if ans, ok := (agentImpl{}).FinalAnswer(m); !ok || ans.Text != "done" {
		t.Fatalf("%+v %v", ans, ok)
	}
	sids.Write(sid, "0b5e3c1e-0000-4000-8000-000000000001")
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered from the conversation before: %+v", ans)
	}

	m, sid, write = wrapUpHome(t, "sunread")
	write(wuPrompt, wuNextEnd, stop)
	// A directory opens and does not read, whoever runs the test.
	if err := os.MkdirAll(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "-newer", sid+".jsonl"), 0o700); err != nil {
		t.Fatal(err)
	}
	if n := len(jsonlByMtime(sid)); n != 2 {
		t.Fatalf("found %d logs, want 2", n)
	}
	if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Errorf("answered past a log it could not read: %+v", ans)
	}
}
