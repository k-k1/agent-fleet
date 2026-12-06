package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/limitepoch"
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
	wuBlockErr  = `{"type":"attachment","timestamp":"2026-12-02T13:25:34.400Z","attachment":{"type":"hook_blocking_error","hookEvent":"Stop"}}`
	wuBlockFb   = `{"type":"user","isMeta":true,"timestamp":"2026-12-02T13:25:34.500Z","message":{"role":"user","content":"Stop hook feedback: run the tests"}}`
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
		{"a queued prompt consumed after the stop, no reply yet", []string{wuPrompt, wuGrace, wuEnd, wuQueued}, false},
		{"a Stop hook blocked the first end and the turn went on", []string{wuPrompt, wuGrace, wuToolUse, wuToolResult, wuNextEnd, wuBlockErr, wuBlockFb, wuSummary, wuToolUse, wuToolResult, wuEnd, wuSummary}, true},
		{"the final Stop is blocked, the turn goes on", []string{wuPrompt, wuGrace, wuEnd, wuBlockErr, wuBlockFb, wuSummary}, false},
		{"the final Stop is blocked, error attachment only", []string{wuPrompt, wuGrace, wuEnd, wuBlockErr, wuSummary}, false},
		{"the final Stop is blocked, feedback line only", []string{wuPrompt, wuGrace, wuEnd, wuBlockFb, wuSummary}, false},
		{"an earlier blocked Stop, error attachment only", []string{wuPrompt, wuGrace, wuToolUse, wuToolResult, wuNextEnd, wuBlockErr, wuSummary, wuToolUse, wuToolResult, wuEnd, wuSummary}, true},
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
			if tc.c != nil {
				tc.c.CapturedAt = now.Unix() // a real capture always carries its observation time
			}
			at, suffix, ok := wrapUpResetFrom(tc.c, WrapUp{At: end}, time.Time{}, now)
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
		FiveHour:   &capturedWindow{UsedPercent: 100, ResetsAt: reset.Unix()},
		SevenDay:   &capturedWindow{UsedPercent: 30, ResetsAt: reset.Add(96 * time.Hour).Unix()},
		CapturedAt: time.Now().Unix(),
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
	// A queued input consumed after the stop, reply not written yet: neither the stop nor a
	// finished turn since.
	write(wuPrompt, wuGrace, wuEnd, wuSummary, wuQueued)
	if _, ok := tr.AtLimit(m); ok {
		t.Fatal("AtLimit with a queued input consumed after the stop")
	}
	if tr.RanTurnSince(m, episode) {
		t.Fatal("RanTurnSince true while the next input's reply is not written")
	}
	write(wuPrompt, wuGrace, wuEnd, wuNextPrompt, wuRelease, wuNextEnd)
	if tr.RanTurnSince(m, episode.Add(24*time.Hour)) {
		t.Fatal("RanTurnSince true for a turn that ended before the episode")
	}
}

// A capture written after another account signed in describes that account's windows: no
// booking from it.
func TestWrapUpResetIgnoresACaptureAfterAnAccountSwitch(t *testing.T) {
	wrapUpHome(t, "swrapupacct")
	cfg := signInWrapUp(t)
	now := time.Now()
	stop := WrapUp{At: now.Add(-10 * time.Minute)}
	writeCapturedUsage(capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: now.Add(time.Hour).Unix()}, CapturedAt: now.Unix()})
	if _, _, ok := WrapUpResetAt(stop, now); !ok {
		t.Fatal("same account: want a booking")
	}
	signIn(t, cfg, "acct-b-longer-id")
	if _, _, ok := WrapUpResetAt(stop, now); ok {
		t.Fatal("capture after an account switch was used")
	}
	// Once the ledger has recognised B, a stop from before B signed in is still A's.
	if _, ok := limitepoch.Current("claude", accountID(), now); !ok {
		t.Fatal("premise: B not recognised")
	}
	// B's own reading, observed after its sign-in.
	writeCapturedUsage(capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: now.Add(time.Hour).Unix()}, CapturedAt: now.Add(time.Minute).Unix()})
	if _, _, ok := WrapUpResetAt(stop, now); ok {
		t.Fatal("a stop from before the sign-in was booked from the new account's capture")
	}
	signIn(t, cfg, "")
	if _, _, ok := WrapUpResetAt(stop, now); ok {
		t.Fatal("capture used with no known account")
	}
}

// The account switches while the capture is read, and the file holds the new account's reading:
// it is not used for the old account's stop.
func TestWrapUpResetIgnoresASwitchDuringTheRead(t *testing.T) {
	wrapUpHome(t, "swrapupmid")
	cfg := signInWrapUp(t)
	now := time.Now()
	stop := WrapUp{At: now.Add(-10 * time.Minute)}
	full := capturedUsage{FiveHour: &capturedWindow{UsedPercent: 100, ResetsAt: now.Add(time.Hour).Unix()}, CapturedAt: now.Add(time.Minute).Unix()}
	writeCapturedUsage(full)
	orig := readWrapUpCapture
	t.Cleanup(func() { readWrapUpCapture = orig })
	readWrapUpCapture = func() (*capturedUsage, time.Time) {
		signIn(t, cfg, "acct-b-longer-id")
		return orig()
	}
	if _, _, ok := WrapUpResetAt(stop, now); ok {
		t.Fatal("a capture read across an account switch was used")
	}
	readWrapUpCapture = orig
	signIn(t, cfg, "acct-a")
	if _, _, ok := WrapUpResetAt(stop, now); !ok {
		t.Fatal("premise: the same account books")
	}
}

// A stop under the account signed in now, read against a window observed before that sign-in
// (the previous account's, still in the shared file): that window is not this account's.
func TestWrapUpResetFromSkipsWindowsObservedBeforeTheSignIn(t *testing.T) {
	since := time.Unix(1_800_000_000, 0)
	now := since.Add(time.Hour)
	stop := WrapUp{At: since.Add(30 * time.Minute)}
	c := &capturedUsage{
		FiveHour:           &capturedWindow{UsedPercent: 100, ResetsAt: now.Add(time.Hour).Unix()},
		SevenDay:           &capturedWindow{UsedPercent: 100, ResetsAt: now.Add(48 * time.Hour).Unix()},
		FiveHourObservedAt: since.Add(10 * time.Minute).Unix(),
		SevenDayObservedAt: since.Add(-time.Hour).Unix(),
	}
	at, suffix, ok := wrapUpResetFrom(c, stop, since, now)
	if !ok || suffix != sourceWindow5h || at.Unix() != c.FiveHour.ResetsAt {
		t.Fatalf("got %v %q %v, want the 5-hour window observed after the sign-in", at, suffix, ok)
	}
	c.FiveHourObservedAt = since.Add(-time.Minute).Unix()
	if at, _, ok := wrapUpResetFrom(c, stop, since, now); ok {
		t.Fatalf("booked %v from windows observed before the sign-in", at)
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

// An end_turn pushed out of the tail window by bookkeeping, with the session going on after it
// inside the window: no finished turn since, so a booking is not cancelled.
func TestRanTurnSinceKeepsContinuationBehindAFullWindow(t *testing.T) {
	m, _, write := wrapUpHome(t, "swrapupwide")
	tr := agentImpl{}.UsageLimitTraits()
	episode, _ := time.Parse(time.RFC3339, "2026-12-02T13:25:34Z")
	filler := `{"type":"custom-title","customTitle":"` + strings.Repeat("x", 200) + `"}`
	for _, tc := range []struct {
		name string
		then string
		want bool
	}{
		{"nothing after", "", true},
		{"queued input", wuQueued, false},
		{"blocked Stop, attachment only", wuBlockErr, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lines := []string{wuPrompt, wuEnd}
			for i := 0; i < 4000; i++ {
				lines = append(lines, filler)
			}
			if tc.then != "" {
				lines = append(lines, tc.then)
			}
			write(lines...)
			if got := tr.RanTurnSince(m, episode); got != tc.want {
				t.Fatalf("RanTurnSince = %v, want %v", got, tc.want)
			}
		})
	}
}
