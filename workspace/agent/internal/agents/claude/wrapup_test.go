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
	// Inputs that start a turn without a plain text prompt: a message from another session while
	// idle (meta, origin peer), a prompt claude consumed from its queue, an image-only prompt.
	wuPeerMeta  = `{"type":"user","isMeta":true,"origin":{"kind":"peer","name":"sx"},"timestamp":"2026-12-02T14:00:00.000Z","message":{"role":"user","content":"Another Claude session sent a message"}}`
	wuQueued    = `{"type":"attachment","timestamp":"2026-12-02T14:00:00.000Z","attachment":{"type":"queued_command","prompt":"also this"}}`
	wuImageOnly = `{"type":"user","timestamp":"2026-12-02T14:00:00.000Z","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","data":""}}]}}`
)

func TestWrapUpFrom(t *testing.T) {
	ended, _ := time.Parse(time.RFC3339Nano, "2026-12-02T13:25:34.345Z")
	cases := []struct {
		name  string
		lines []string
		want  bool
	}{
		{"grace wrap-up, then bookkeeping", []string{wuPrompt, wuToolUse, wuToolResult, wuGrace, wuToolUse, wuToolResult, wuEnd, wuSummary, wuTitle}, true},
		{"a subagent's prompt does not end the walk", []string{wuPrompt, wuGrace, wuSidechain, wuEnd}, true},
		{"near-limit checkpoint is not a limit", []string{wuPrompt, wuToolUse, wuToolResult, wuNear, wuEnd}, false},
		{"turn still running after the note", []string{wuPrompt, wuGrace, wuToolUse}, false},
		{"turn still running on a tool result", []string{wuPrompt, wuGrace, wuToolUse, wuToolResult}, false},
		{"turn ended on an API error (the abort's shape)", []string{wuPrompt, wuGrace, apiErr("You've hit your session limit · resets 7:50pm", 429)}, false},
		{"an ordinary turn", []string{wuPrompt, wuToolUse, wuToolResult, wuEnd}, false},
		{"note in an earlier turn, a new prompt since", []string{wuPrompt, wuGrace, wuEnd, wuNextPrompt, wuNextEnd}, false},
		{"usage released on the next prompt", []string{wuPrompt, wuGrace, wuEnd, wuNextPrompt, wuRelease, wuNextEnd}, false},
		{"a release ends the walk even with the prompt outside the window", []string{wuGrace, wuEnd, wuRelease, wuNextEnd}, false},
		{"a peer message started the next turn", []string{wuPrompt, wuGrace, wuEnd, wuPeerMeta, wuNextEnd}, false},
		{"a queued prompt started the next turn", []string{wuPrompt, wuGrace, wuEnd, wuQueued, wuNextEnd}, false},
		{"an image-only prompt started the next turn", []string{wuPrompt, wuGrace, wuEnd, wuImageOnly, wuNextEnd}, false},
		{"a peer message steered into the wrapped-up turn", []string{wuGrace, wuToolUse, wuPeerMeta, wuNextEnd}, false},
		{"a queued prompt steered into the wrapped-up turn", []string{wuGrace, wuToolUse, wuToolResult, wuQueued, wuNextEnd}, false},
		{"an image-only prompt after the note", []string{wuGrace, wuToolUse, wuToolResult, wuImageOnly, wuNextEnd}, false},
		{"an earlier turn's end bounds the walk", []string{wuGrace, wuEnd, wuToolUse, wuToolResult, wuNextEnd}, false},
		{"an earlier Stop's summary bounds the walk", []string{wuGrace, wuToolUse, wuSummary, wuToolUse, wuToolResult, wuNextEnd}, false},
		{"note beyond the window", []string{wuToolUse, wuToolResult, wuEnd}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, ok, found := wrapUpFrom(toLines(tc.lines...))
			if !found || ok != tc.want {
				t.Fatalf("wrapUpFrom = %+v ok=%v found=%v, want ok=%v", w, ok, found, tc.want)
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
		name   string
		c      *capturedUsage
		want   int64 // 0 = nothing booked
		suffix string
	}{
		{"5-hour full", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: in(2 * time.Hour)}, SevenDay: &capturedWindow{UsedPercent: 60, ResetsAt: in(72 * time.Hour)}}, in(2 * time.Hour), sourceWindow5h},
		{"weekly full only", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 40, ResetsAt: in(2 * time.Hour)}, SevenDay: &capturedWindow{UsedPercent: 100, ResetsAt: in(72 * time.Hour)}}, in(72 * time.Hour), sourceWindowWeekly},
		{"weekly full, both reset at the same instant", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 40, ResetsAt: in(2 * time.Hour)}, SevenDay: &capturedWindow{UsedPercent: 100, ResetsAt: in(2 * time.Hour)}}, in(2 * time.Hour), sourceWindowWeekly},
		{"both full: the earlier", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 97, ResetsAt: in(2 * time.Hour)}, SevenDay: &capturedWindow{UsedPercent: 100, ResetsAt: in(72 * time.Hour)}}, in(2 * time.Hour), sourceWindow5h},
		{"no window full", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 80, ResetsAt: in(2 * time.Hour)}}, 0, ""},
		{"full window already reset before the turn ended", &capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: in(-20 * time.Minute)}}, 0, ""},
		{"no capture", nil, 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at, suffix, ok := wrapUpResetFrom(tc.c, WrapUp{At: end}, now)
			if tc.want == 0 {
				if ok {
					t.Fatalf("booked %v, want nothing", at)
				}
				return
			}
			if !ok || at.Unix() != tc.want || suffix != tc.suffix {
				t.Fatalf("reset = %v %q ok=%v, want %v %q", at, suffix, ok, time.Unix(tc.want, 0), tc.suffix)
			}
		})
	}
}

// wrapUpHome points the claude config at a temp dir and returns a session and a writer for its
// transcript.
func wrapUpHome(t *testing.T, name string) (session.Meta, string, func(lines ...string)) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	m := session.Meta{Name: name, Dir: "/proj"}
	sid := session.UUID(m.Dir, m.Name)
	dir := filepath.Join(home, ".claude", "projects", "-proj")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wrapUpServed.Delete(sid) })
	return m, sid, func(lines ...string) {
		t.Helper()
		body := ""
		for _, l := range lines {
			body += l + "\n"
		}
		if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestWrapUpThroughTraits drives the claude traits the sweep uses: a wrapped-up tail is a window
// limit with a capture-decided instant that is not "a turn run since", and a later prompt clears it.
func TestWrapUpThroughTraits(t *testing.T) {
	m, _, write := wrapUpHome(t, "swrapup")
	signInWrapUp(t)
	reset := time.Now().Add(3 * time.Hour).Truncate(time.Second)
	writeCapturedUsage(capturedUsage{
		FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: reset.Unix()},
		SevenDay: &capturedWindow{UsedPercent: 30, ResetsAt: reset.Add(96 * time.Hour).Unix()},
	})
	tr := agentImpl{}.UsageLimitTraits()
	if !tr.ListProbe {
		t.Fatal("ListProbe off: a wrapped-up queue run reads idle until the sweep")
	}

	write(wuPrompt, wuGrace, wuEnd, wuSummary)
	if kind, ok := tr.AtLimit(m); !ok || kind != agents.LimitWindow {
		t.Fatalf("AtLimit = %q, %v; want a window limit", kind, ok)
	}
	at, source, ok := tr.ResetAt(m, false, time.Now())
	if !ok || !at.Equal(reset) || source != wrapUpSource+sourceWindow5h {
		t.Fatalf("ResetAt = %v %q %v; want %v %q", at, source, ok, reset, wrapUpSource+sourceWindow5h)
	}
	// The episode opens in the same second as the end_turn (truncated to RFC3339, as the episode
	// file stores it): that record is the stop, not a turn run since.
	episode, _ := time.Parse(time.RFC3339, "2026-12-02T13:25:34Z")
	if tr.RanTurnSince(m, episode) {
		t.Fatal("RanTurnSince read the wrap-up's own end_turn as a turn after the episode")
	}

	write(wuPrompt, wuGrace, wuEnd, wuNextPrompt, wuRelease, wuNextEnd)
	if _, ok := tr.AtLimit(m); ok {
		t.Fatal("AtLimit after a released prompt, want false")
	}
	if !tr.RanTurnSince(m, episode) {
		t.Fatal("RanTurnSince false for a clean turn after the episode")
	}
}

// TestWrapUpResetAnsweredOnce: a past reset is answered once per stop, so a resume that did not
// land is not rebooked every few minutes against the same stop; a new stop is answered again.
func TestWrapUpResetAnsweredOnce(t *testing.T) {
	_, sid, _ := wrapUpHome(t, "swrapuponce")
	signInWrapUp(t)
	now := time.Now()
	stop := WrapUp{At: now.Add(-3 * time.Hour)}
	past := now.Add(-time.Hour).Truncate(time.Second)
	writeCapturedUsage(capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: past.Unix()}})

	if at, _, ok := WrapUpResetAt(sid, stop, now); !ok || !at.Equal(past) {
		t.Fatalf("first detection after the reset = %v %v, want %v once", at, ok, past)
	}
	if _, _, ok := WrapUpResetAt(sid, stop, now.Add(5*time.Minute)); ok {
		t.Fatal("same stop, same past reset answered again")
	}
	if _, _, ok := WrapUpResetAt(sid, WrapUp{At: now.Add(-2 * time.Hour)}, now.Add(5*time.Minute)); !ok {
		t.Fatal("a new stop was refused")
	}

	// A future reset answered again (a booking that failed at the CP is retried).
	future := now.Add(time.Hour).Truncate(time.Second)
	writeCapturedUsage(capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: future.Unix()}})
	for i := 0; i < 2; i++ {
		if _, _, ok := WrapUpResetAt(sid, stop, now); !ok {
			t.Fatalf("future reset refused on call %d", i+1)
		}
	}
}

// A capture written after another account signed in describes that account's windows: no
// booking from it.
func TestWrapUpResetIgnoresACaptureAfterAnAccountSwitch(t *testing.T) {
	_, sid, _ := wrapUpHome(t, "swrapupacct")
	cfg := signInWrapUp(t)
	now := time.Now()
	stop := WrapUp{At: now.Add(-10 * time.Minute)}
	writeCapturedUsage(capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: now.Add(time.Hour).Unix()}})
	if _, _, ok := WrapUpResetAt(sid, stop, now); !ok {
		t.Fatal("same account: want a booking")
	}
	signIn(t, cfg, "acct-b-longer-id")
	if _, _, ok := WrapUpResetAt(sid, stop, now); ok {
		t.Fatal("capture after an account switch was used")
	}
	signIn(t, cfg, "")
	if _, _, ok := WrapUpResetAt(sid, stop, now); ok {
		t.Fatal("capture used with no known account")
	}
}

// signInWrapUp signs the temp config dir in as one account and returns the dir.
func signInWrapUp(t *testing.T) string {
	t.Helper()
	cfg := os.Getenv("CLAUDE_CONFIG_DIR")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	signIn(t, cfg, "acct-a")
	_ = accountID()
	return cfg
}

// readLimitTail keeps the abort reading it replaced on the traits: a limit abort, a retryable
// abort, and an abort whose record sits behind more than one tail window of bookkeeping.
func TestReadLimitTailAbort(t *testing.T) {
	_, sid, write := wrapUpHome(t, "swrapupabort")
	limit := apiErr("You've hit your session limit · resets 7:50pm (Asia/Tokyo)", 429)

	write(wuPrompt, limit)
	if lt := readLimitTail(sid); !lt.atLimit || lt.kind != LimitWindow || lt.wrapped || lt.abort.Msg == "" {
		t.Fatalf("limit abort: %+v", lt)
	}
	write(wuPrompt, apiErr("API Error: Connection error.", 0))
	if lt := readLimitTail(sid); lt.atLimit || lt.abort.Msg == "" {
		t.Fatalf("retryable abort: %+v", lt)
	}
	pad := make([]string, 0, 3000)
	pad = append(pad, wuPrompt, limit)
	filler := `{"type":"custom-title","customTitle":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}`
	for i := 0; i < 4000; i++ {
		pad = append(pad, filler)
	}
	write(pad...)
	if lt := readLimitTail(sid); !lt.atLimit {
		t.Fatalf("abort behind a full window of bookkeeping: %+v", lt)
	}
}
