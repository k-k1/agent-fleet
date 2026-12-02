package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The records below keep the shape claude 2.1.334 wrote on a queue run that stopped at its limit
// (#5691); the message texts are shortened.
const (
	wuPrompt     = `{"type":"user","timestamp":"2026-12-02T13:00:00.000Z","message":{"role":"user","content":"implement it"}}`
	wuToolUse    = `{"type":"assistant","timestamp":"2026-12-02T13:24:01.847Z","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","name":"Bash"}]}}`
	wuToolResult = `{"type":"user","timestamp":"2026-12-02T13:24:02.103Z","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`
	wuGrace      = `{"type":"user","isMeta":true,"turnCompanion":true,"usageLimitNote":"wrap_up","timestamp":"2026-12-02T13:24:02.129Z","message":{"role":"user","content":"[Usage limit reached; a short grace allowance remains, then this turn is cut off without warning.]"}}`
	wuNear       = `{"type":"user","isMeta":true,"turnCompanion":true,"usageLimitNote":"near_limit","timestamp":"2026-12-02T13:24:02.129Z","message":{"role":"user","content":"[Usage limit approaching. Checkpoint now: finish the current step.]"}}`
	wuRelease    = `{"type":"user","isMeta":true,"turnCompanion":true,"usageLimitNote":"release","timestamp":"2026-12-02T14:15:02.313Z","message":{"role":"user","content":"[Earlier usage-limit notes no longer apply. Continue working normally.]"}}`
	wuEnd        = `{"type":"assistant","timestamp":"2026-12-02T13:25:34.345Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Held: usage limit reached"}]}}`
	wuSummary    = `{"type":"system","subtype":"stop_hook_summary","timestamp":"2026-12-02T13:25:34.859Z"}`
	wuTitle      = `{"type":"custom-title","customTitle":"x"}`
	wuSidechain  = `{"type":"user","isSidechain":true,"timestamp":"2026-12-02T13:24:30.000Z","message":{"role":"user","content":"subagent task"}}`
	wuNextPrompt = `{"type":"user","timestamp":"2026-12-02T14:15:02.170Z","message":{"role":"user","content":"carry on"}}`
	wuNextEnd    = `{"type":"assistant","timestamp":"2026-12-02T14:15:58.407Z","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`
)

func TestWrapUpFrom(t *testing.T) {
	ended, _ := time.Parse(time.RFC3339, "2026-12-02T13:25:34.345Z")
	cases := []struct {
		name  string
		lines []string
		want  bool
		note  string
	}{
		{"grace wrap-up, then bookkeeping", []string{wuPrompt, wuToolUse, wuToolResult, wuGrace, wuToolUse, wuToolResult, wuEnd, wuSummary, wuTitle}, true, wrapUpNoteGrace},
		{"near-limit checkpoint", []string{wuPrompt, wuToolUse, wuToolResult, wuNear, wuEnd}, true, wrapUpNoteNear},
		{"a subagent's prompt does not end the walk", []string{wuPrompt, wuGrace, wuSidechain, wuEnd}, true, wrapUpNoteGrace},
		{"turn still running after the note", []string{wuPrompt, wuGrace, wuToolUse}, false, ""},
		{"turn still running on a tool result", []string{wuPrompt, wuGrace, wuToolUse, wuToolResult}, false, ""},
		{"turn ended on an API error (UsageLimitAbort's shape)", []string{wuPrompt, wuGrace, apiErr("You've hit your session limit · resets 7:50pm", 429)}, false, ""},
		{"an ordinary turn", []string{wuPrompt, wuToolUse, wuToolResult, wuEnd}, false, ""},
		{"note in an earlier turn, a new prompt since", []string{wuPrompt, wuGrace, wuEnd, wuNextPrompt, wuNextEnd}, false, ""},
		{"usage released on the next prompt", []string{wuPrompt, wuGrace, wuEnd, wuNextPrompt, wuRelease, wuNextEnd}, false, ""},
		{"a release ends the walk even with the prompt outside the window", []string{wuGrace, wuEnd, wuRelease, wuNextEnd}, false, ""},
		{"note beyond the window", []string{wuToolUse, wuToolResult, wuEnd}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, ok, found := wrapUpFrom(toLines(tc.lines...))
			if !found || ok != tc.want || w.Note != tc.note {
				t.Fatalf("wrapUpFrom = %+v ok=%v found=%v, want ok=%v note=%q", w, ok, found, tc.want, tc.note)
			}
			if ok && !w.At.Equal(ended) {
				t.Fatalf("At = %v, want the turn's end %v", w.At, ended)
			}
		})
	}
	if _, ok, found := wrapUpFrom(toLines(wuSummary, wuTitle)); ok || found {
		t.Fatalf("bookkeeping only: ok=%v found=%v, want neither", ok, found)
	}
}

func TestWrapUpResetFrom(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	end := now.Add(-10 * time.Minute)
	in := func(d time.Duration) int64 { return now.Add(d).Unix() }
	cases := []struct {
		name string
		c    *capturedUsage
		want int64 // 0 = nothing booked
	}{
		{"5-hour full", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: in(2 * time.Hour)}, SevenDay: &capturedWindow{UsedPercent: 60, ResetsAt: in(72 * time.Hour)}}, in(2 * time.Hour)},
		{"weekly full only", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 40, ResetsAt: in(2 * time.Hour)}, SevenDay: &capturedWindow{UsedPercent: 100, ResetsAt: in(72 * time.Hour)}}, in(72 * time.Hour)},
		{"both full: the earlier", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 97, ResetsAt: in(2 * time.Hour)}, SevenDay: &capturedWindow{UsedPercent: 100, ResetsAt: in(72 * time.Hour)}}, in(2 * time.Hour)},
		{"no window full", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 80, ResetsAt: in(2 * time.Hour)}}, 0},
		{"full window already reset before the turn ended", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: in(-20 * time.Minute)}}, 0},
		{"no capture", nil, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at, ok := wrapUpResetFrom(tc.c, WrapUp{Note: wrapUpNoteGrace, At: end}, now)
			if tc.want == 0 {
				if ok {
					t.Fatalf("booked %v, want nothing", at)
				}
				return
			}
			if !ok || at.Unix() != tc.want {
				t.Fatalf("reset = %v ok=%v, want %v", at, ok, time.Unix(tc.want, 0))
			}
		})
	}
}

// TestWrapUpThroughTraits drives the claude traits the sweep uses: a wrapped-up tail is a window
// limit with a capture-decided instant, and a later prompt clears it.
func TestWrapUpThroughTraits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	m := session.Meta{Name: "swrapup", Dir: "/proj"}
	sid := session.UUID(m.Dir, m.Name)
	dir := filepath.Join(home, ".claude", "projects", "-proj")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(lines ...string) {
		t.Helper()
		body := ""
		for _, l := range lines {
			body += l + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	writeCapturedUsage(capturedUsage{
		FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: reset.Unix()},
		SevenDay: &capturedWindow{UsedPercent: 30, ResetsAt: reset.Add(96 * time.Hour).Unix()},
	})
	tr := agentImpl{}.UsageLimitTraits()

	write(wuPrompt, wuGrace, wuEnd, wuSummary)
	if kind, ok := tr.AtLimit(m); !ok || kind != agents.LimitWindow {
		t.Fatalf("AtLimit = %q, %v; want a window limit", kind, ok)
	}
	at, source, ok := tr.ResetAt(m, false, time.Now())
	if !ok || !at.Equal(reset) || source != wrapUpSource+sourceWindow5h {
		t.Fatalf("ResetAt = %v %q %v; want %v %q", at, source, ok, reset, wrapUpSource+sourceWindow5h)
	}

	write(wuPrompt, wuGrace, wuEnd, wuNextPrompt, wuRelease, wuNextEnd)
	if _, ok := tr.AtLimit(m); ok {
		t.Fatal("AtLimit after a released prompt, want false")
	}
}
