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
	if _, ok := (agentImpl{}).FinalAnswer(m); ok {
		t.Error("a session without a transcript was read")
	}
	for _, c := range []struct {
		name  string
		lines []string
		text  string
		ok    bool
	}{
		{"completed", []string{wuPrompt, onTheWay, wuToolResult, wuNextEnd, wuSummary, wuTitle}, "done", true},
		{"a subagent's end after it", []string{wuPrompt, wuNextEnd, sideAnswer}, "done", true},
		{"still running", []string{wuPrompt, wuNextEnd, wuNextPrompt, onTheWay}, "", true},
		{"the next prompt is in", []string{wuPrompt, wuNextEnd, wuNextPrompt}, "", true},
		{"a queued prompt was taken up", []string{wuPrompt, wuNextEnd, wuQueued}, "", true},
		{"a hook sent the turn on", []string{wuPrompt, wuNextEnd, wuBlockErr, wuSummary}, "", true},
		{"interrupted", []string{wuPrompt, onTheWay, interrupted}, "", true},
		{"failed", []string{wuPrompt, wuNextEnd, wuNextPrompt, apiError}, "", true},
		{"wrapped up at the usage limit", []string{wuPrompt, wuToolUse, wuToolResult, wuGrace, wuEnd, wuSummary}, "", true},
		{"ended without a text", []string{wuPrompt, silent}, "", true},
		{"a half-written line after the end", []string{wuPrompt, wuNextEnd, `{"type":"user","mess`}, "", false},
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
	for name, tail := range map[string]string{
		"one huge record":     `{"type":"user","message":{"content":"` + strings.Repeat("x", transcriptTailWindow) + `"}}`,
		"only bookkeeping":    strings.Repeat(wuTitle+"\n", transcriptTailWindow/len(wuTitle)+1),
		"a half-written line": `{"type":"user","mess`,
	} {
		t.Run(name, func(t *testing.T) {
			m, sid, write := wrapUpHome(t, "sfinal")
			// Both are there before the first read: the search for a session's logs is memoized.
			older := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "-older", sid+".jsonl")
			if err := os.MkdirAll(filepath.Dir(older), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(older, []byte(wuNextEnd+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(older, time.Time{}, time.Now().Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			write(wuPrompt, wuNextEnd, wuNextPrompt, tail)
			if n := len(jsonlByMtime(sid)); n != 2 {
				t.Fatalf("found %d logs, want 2", n)
			}
			if ans, ok := (agentImpl{}).FinalAnswer(m); ok {
				t.Errorf("answered from what it could not read: %+v", ans)
			}
		})
	}
}
