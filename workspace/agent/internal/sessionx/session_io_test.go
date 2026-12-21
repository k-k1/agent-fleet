package sessionx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Every sender that types a prompt into a codex pane — send_to_session, the scheduler's
// reuse send, /turn — goes through this handler. Keep it on the same bracketed-paste
// primitive deliverInitialPrompt uses, so a regression cannot fix launches while leaving
// the mid-session sends broken (codex eats an Enter bundled into a fast literal stream).
func TestHandleSessionInputUsesBracketedPasteForCodex(t *testing.T) {
	// AF_SESSIONS_DIR alone is not enough: HandleSessionInput also touches the status store and
	// the credential store, so without isolation it leaves session-status/<sid>.json and
	// secrets.enc.lock in the user's real ~/.config/agent-fleet (measured; the other tests in
	// this family already go through withTempHome).
	withTempHome(t)
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	stdinPath := filepath.Join(bin, "tmux.stdin")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%7\n' ;;
  load-buffer) /bin/cat > "$TMUX_TEST_STDIN" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("TMUX_TEST_STDIN", stdinPath)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))

	const name = "launch_codex"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex})
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/input",
		strings.NewReader(`{"prompt":"a long launch prompt"}`))
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	HandleSessionInput(rec, req)
	WaitInputMirrors() // see postInput
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	commands, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(commands)
	if !strings.Contains(got, "load-buffer -b af-prompt-"+name+"-") ||
		!strings.Contains(got, "paste-buffer -p -d -b af-prompt-"+name+"-") ||
		!strings.Contains(got, "send-keys -t %7 Enter") {
		t.Fatalf("tmux commands = %q, want load + bracketed paste + Enter", got)
	}
}

func TestRememberCodexTUIModePersistsMirrorToggle(t *testing.T) {
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	const name = "codex_mode_memory"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex})

	rememberCodexTUIMode(name, "/plan", nil)
	m, _ := session.ReadMeta(name)
	if m.Mode != "plan" {
		t.Fatalf("/plan mode = %q, want plan", m.Mode)
	}

	rememberCodexTUIMode(name, "", []string{"BTab"})
	m, _ = session.ReadMeta(name)
	if m.Mode != "normal" {
		t.Fatalf("BTab from plan mode = %q, want normal", m.Mode)
	}

	rememberCodexTUIMode(name, "", []string{"BTab"})
	m, _ = session.ReadMeta(name)
	if m.Mode != "plan" {
		t.Fatalf("BTab from normal mode = %q, want plan", m.Mode)
	}

	rememberCodexTUIMode(name, "/model", nil)
	m, _ = session.ReadMeta(name)
	if m.Mode != "plan" {
		t.Fatalf("unrelated slash command changed mode to %q", m.Mode)
	}
}

// Codex and OpenCode need an explicit bracketed-paste boundary before the submit
// Enter. A raw send-keys -l burst leaves their paste detector active and can swallow
// Enter, which is especially visible in create_session's first prompt delivery.
// A paste whose buffer never loaded sent nothing to the pane: the error says so, and neither the
// paste nor the Enter runs. One that failed at the paste may have landed, and does not.
func TestTypeLineAndSubmitMarksAFailureBeforeAnythingWasTyped(t *testing.T) {
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  load-buffer) /bin/cat > /dev/null; [ -n "$FAIL_LOAD" ] && exit 1 ;;
  paste-buffer) [ -n "$FAIL_PASTE" ] && exit 1 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	name := "paste_fail"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex})

	t.Setenv("FAIL_LOAD", "1")
	err := typeLineAndSubmit(name, "%7", "first line\nsecond line")
	if err == nil || !errors.Is(err, errPromptNotTyped) {
		t.Fatalf("load-buffer failure = %v, want errPromptNotTyped", err)
	}
	got, _ := os.ReadFile(logPath)
	if strings.Contains(string(got), "paste-buffer -p") || strings.Contains(string(got), "Enter") {
		t.Fatalf("tmux commands after a failed load = %q, want no paste and no Enter", got)
	}

	t.Setenv("FAIL_LOAD", "")
	t.Setenv("FAIL_PASTE", "1")
	if err := typeLineAndSubmit(name, "%7", "first line\nsecond line"); err == nil || errors.Is(err, errPromptNotTyped) {
		t.Fatalf("paste-buffer failure = %v, want an error that is not errPromptNotTyped", err)
	}
}

func TestTypeLineAndSubmitUsesBracketedPasteForTUIs(t *testing.T) {
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	stdinPath := filepath.Join(bin, "tmux.stdin")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
if [ "$1" = "load-buffer" ]; then
  /bin/cat > "$TMUX_TEST_STDIN"
fi
`
	tmux := filepath.Join(bin, "tmux")
	if err := os.WriteFile(tmux, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("TMUX_TEST_STDIN", stdinPath)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))

	for _, kind := range []string{session.KindCodex, session.KindOpencode} {
		t.Run(kind, func(t *testing.T) {
			if err := os.WriteFile(logPath, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			name := "paste_" + kind
			session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: kind})
			const prompt = "first line\nsecond line"
			if err := typeLineAndSubmit(name, "%7", prompt); err != nil {
				t.Fatalf("typeLineAndSubmit: %v", err)
			}
			got, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			commands := string(got)
			if !strings.Contains(commands, "load-buffer -b af-prompt-"+name+"-") ||
				!strings.Contains(commands, "paste-buffer -p -d -b af-prompt-"+name+"-") ||
				!strings.Contains(commands, "send-keys -t %7 Enter") {
				t.Fatalf("tmux commands = %q, want load + bracketed paste + Enter", commands)
			}
			pasted, err := os.ReadFile(stdinPath)
			if err != nil {
				t.Fatal(err)
			}
			if string(pasted) != prompt {
				t.Fatalf("pasted text = %q, want %q", pasted, prompt)
			}
		})
	}
}

// A {prompt} sent while an interaction is pending would be typed into that modal,
// which swallows the text and lets the Enter confirm its highlighted row: a wrong
// AUQ answer (docs/build/92), a SILENT PLAN APPROVAL, or a silent permission grant.
// The gate is a whitelist — only idle (new turn) and working (steering) pass — so a
// state added upstream blocks by default instead of quietly joining the hole.
func TestPromptBlockerGatesPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const name = "auq_guard"
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	sid := session.UUID(dir, name)

	if got := promptBlocker(name); got != "" {
		t.Fatalf("no status recorded yet — must read as free, got %q", got)
	}
	for _, blocked := range []string{"question", "plan", "permission", "some-new-state"} {
		status.Persist(sid, blocked)
		if got := promptBlocker(name); got != blocked {
			t.Fatalf("status=%s must gate the {prompt} path, got %q", blocked, got)
		}
	}
	// Free states: a new turn (idle) and steering the running one (working) must pass —
	// blocking "working" would break every steer / queued injection.
	for _, free := range []string{"idle", "working"} {
		status.Persist(sid, free)
		if got := promptBlocker(name); got != "" {
			t.Fatalf("status=%s must not gate prompts, got %q", free, got)
		}
	}
	if got := promptBlocker("no_such_session"); got != "" {
		t.Fatalf("unknown session must read as free, got %q", got)
	}
	// AskUserQuestion / ExitPlanMode fire their OWN permission_prompt between the tool's
	// PreToolUse and PostToolUse, so the stored state reads "permission" while the
	// terminal still shows the question menu / the plan dialog. The refusal must name the
	// modal that is really up — telling the operator to answer from the permission card when a
	// plan is up sends them to a card the Console isn't even showing (it suppresses the
	// permission there).
	status.Persist(sid, "permission")
	status.WritePendingPlan(sid, "# 作業計画")
	if got := promptBlocker(name); got != "plan" {
		t.Fatalf("permission state with a captured plan = %q, want plan", got)
	}
	status.WritePendingQuestion(sid, []byte(`[{"question":"q"}]`))
	if got := promptBlocker(name); got != "question" {
		t.Fatalf("a captured question outranks the plan, got %q", got)
	}
	status.RemovePendingQuestion(sid)
	status.RemovePendingPlan(sid)
	if got := promptBlocker(name); got != "permission" {
		t.Fatalf("a genuine tool permission must stay permission, got %q", got)
	}
}

// Each blocking state gets its own wire code so the Console can explain it; the
// question code keeps its exact historical spelling (the CP scheduler, the MCP drive
// tools and the err.<code> i18n catalogs all classify on it).
func TestBlockedErrCode(t *testing.T) {
	for state, want := range map[string]string{
		"question":   "question_pending",
		"plan":       "plan_pending",
		"permission": "permission_pending",
		"whatever":   "interaction_pending",
		// codex's screens outside a modal (#1263): no card decides them, so they share the
		// generic code and name the screen in their own message.
		"update":       "interaction_pending",
		"locked":       "interaction_pending",
		"model_switch": "interaction_pending",
	} {
		if got := blockedErrCode(state); got != want {
			t.Errorf("blockedErrCode(%q) = %q, want %q", state, got, want)
		}
		if blockedErrMessage(state) == "" {
			t.Errorf("blockedErrMessage(%q) is empty", state)
		}
		if state != "whatever" && blockedErrMessage(state) == blockedErrMessage("whatever") {
			t.Errorf("blockedErrMessage(%q) is the generic fallback", state)
		}
	}
}

// Regression: a {prompt} sent while an ExitPlanMode approval is pending used to be
// TYPED INTO THE DIALOG, where the text is swallowed and the trailing Enter confirms
// the first row — always an approval. Every non-Console sender could reach it
// (SendSelectionModal, memo / scheduler injections, send_to_session, the bridge). The
// handler must refuse with 409 plan_pending and send NOTHING to the pane.
func TestHandleSessionInputRefusesPendingPlan(t *testing.T) {
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%7\n' ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))

	const name = "plan_guard"
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	status.Persist(session.UUID(dir, name), "plan")

	rec := postInput(t, name, `{"prompt":"別件のメモです"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "plan_pending") {
		t.Fatalf("status = %d, body = %s, want 409 plan_pending", rec.Code, rec.Body.String())
	}
	if b, err := os.ReadFile(logPath); err == nil && strings.Contains(string(b), "send-keys") {
		t.Fatalf("nothing may be typed into the plan dialog, tmux commands = %q", b)
	}
}

func postInput(t *testing.T, name, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/sessions/"+name+"/input", strings.NewReader(body))
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	HandleSessionInput(rec, req)
	// A typed (Console) input starts a detached chat-mirror goroutine that reads the
	// secrets store under $HOME. It must finish before the test's temp dirs are removed,
	// or TempDir cleanup fails with "directory not empty" (flaky; #3410). Waiting here
	// covers every caller, including tests that never go through withTempHome.
	WaitInputMirrors()
	return rec
}

// A scheduled fire with report-on-completion OFF carries no report_to, and the badge
// origin used to be recorded INSIDE the report_to branch — so every default-settings
// schedule (the Console checkbox is off by default) and the usage-limit auto-resume
// (report:false by construction) landed in the mirror as if the user had typed it. The
// origin must be remembered from `source` alone; the instruction ledger must still stay
// empty, since there is no conversation to report back to.
func TestScheduledInputWithoutReportToStillBadges(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%3\n' ;;
  load-buffer) /bin/cat > /dev/null ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))

	const name = "sched_no_report"
	const prompt = "利用上限がリセットされました。続けてください。"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})

	if rec := postInput(t, name, `{"prompt":"`+prompt+`","source":"schedule"}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	turns := []transcript.Turn{{Role: "user", Text: prompt}}
	tagInjectedTurns(name, turns)
	if turns[0].Source != TurnSourceSchedule {
		t.Errorf("Source = %q, want %q (mirror badge)", turns[0].Source, TurnSourceSchedule)
	}
	if rows := chatx.ReadInstrRows(name); len(rows) != 0 {
		t.Errorf("instruction ledger = %d rows, want 0 (report_to empty = nowhere to report back to)", len(rows))
	}
}

// TestPeerInputRecordsBadgeOriginBeforeDelivery pins that the badge origin is recorded BEFORE
// anything is typed (see the comment on recordInjection). Tagging re-reads the store on every
// request, so if the record lands after the user line in the transcript, a poll arriving in
// that window returns the same turn with no origin, and since the mirror never re-fetches a
// turn it already has, the peer badge disappears from the screen for good. A peer send always
// goes through delivery confirmation, which waits for the user line to appear, so with the
// record behind it that window opened every single time (measured: 524ms).
//
// The fake tmux copies the store at the moment of typing and, in the same breath, pretends
// claude wrote the user line. Origin present in that copy is the proof of the ordering.
func TestPeerInputRecordsBadgeOriginBeforeDelivery(t *testing.T) {
	freshPeerRate(t)
	home := t.TempDir()
	bin := t.TempDir()
	snapshot := filepath.Join(bin, "store-at-typing-time.json")

	const name = "peer_to"
	const from = "peer_from"
	dir := t.TempDir()
	// The conversation jsonl that delivery confirmation reads as evidence, placed to match the
	// glob in claude.jsonlPaths.
	jsonl := filepath.Join(home, "claude", "projects", "p", session.UUID(dir, name)+".jsonl")
	if err := os.MkdirAll(filepath.Dir(jsonl), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jsonl, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	script := `#!/bin/sh
printf '%s\n' "$*" >> "$AF_TEST_SNAPSHOT.log"
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%9\n'; exit 0 ;;
esac
case "$*" in
  *" -l "*)
    /bin/cp "$AF_TEST_STORE" "$AF_TEST_SNAPSHOT" 2>/dev/null
    printf '{"type":"user","message":{"role":"user","content":"typed"}}\n' >> "$AF_TEST_JSONL"
    ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	t.Setenv("AF_TEST_STORE", injectionStore.Path(name))
	t.Setenv("AF_TEST_SNAPSHOT", snapshot)
	t.Setenv("AF_TEST_JSONL", jsonl)

	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	session.WriteMeta(session.Meta{Name: from, Dir: t.TempDir(), Kind: session.KindClaude})

	body := `{"prompt":"CI が赤いので直してほしい","peer_from":"` + from + `","peer_intent":"request"}`
	if rec := postInput(t, name, body); rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	at, err := os.ReadFile(snapshot)
	if err != nil {
		lg, _ := os.ReadFile(snapshot + ".log")
		t.Fatalf("no origin store at the moment of typing (the record happens after delivery): %v\ntmux=%s\nstore=%s", err, lg, injectionStore.Path(name))
	}
	if !strings.Contains(string(at), `"source":"peer"`) {
		t.Fatalf("store at the moment of typing = %s, want a peer origin", at)
	}

	// And the tag must actually be applied. Matching happens against the body WITH its
	// envelope: what stays in the transcript is the string after the server prefixed it, so
	// remembering the bare message would never match.
	list, _ := injectionStore.Read(name)
	if len(list) != 1 {
		t.Fatalf("records = %+v, want 1", list)
	}
	if !strings.HasPrefix(list[0].Text, "[agent-fleet:peer from="+from+" ") {
		t.Fatalf("recorded body = %q, want it with the envelope", list[0].Text)
	}
	turns := []transcript.Turn{{Role: "user", Text: list[0].Text}}
	tagInjectedTurns(name, turns)
	if turns[0].Source != turnSourcePeer {
		t.Errorf("Source = %q, want %q (the mirror badge)", turns[0].Source, turnSourcePeer)
	}
	if rows := chatx.ReadInstrRows(name); len(rows) != 0 {
		t.Errorf("instruction ledger = %d rows, want 0 (peer does not touch the arm - ADR 0041 decision 4)", len(rows))
	}
}

// Regression for the sx37vu7 handoff bug (assistant chat's send_to_session): a managed
// session's {prompt} must route to its ThreadHandle, not the tmux not_running check —
// a live managed session has no tmux pane, so the old code 409'd on every send. claude
// has no managed driver (ADR 0015) so this exercises the same "no driver registered"
// path as /turn's equivalent test, confirming /input now shares its branch.
func TestHandleSessionInputManagedUnavailable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	const name = "input_managed"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude, Driver: session.DriverManaged})

	rec := postInput(t, name, `{"prompt":"x"}`)
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), "driver_unavailable") {
		t.Fatalf("status = %d, body = %s, want 501 driver_unavailable (not 409 not_running)", rec.Code, rec.Body.String())
	}
}

func TestClipOutputTail(t *testing.T) {
	// max<=0 disables it (the old behaviour: no clipping).
	if out, clipped := clipOutputTail("abc", 0); clipped || out != "abc" {
		t.Fatalf("max=0: (%q, %v)", out, clipped)
	}
	// Within the limit, unchanged.
	if out, clipped := clipOutputTail("abc", 3); clipped || out != "abc" {
		t.Fatalf("fits: (%q, %v)", out, clipped)
	}
	// Over the limit: the last max bytes, with the elision marker in front.
	out, clipped := clipOutputTail("0123456789", 4)
	if !clipped || out != sessionOutputClipNote+"6789" {
		t.Fatalf("clip: (%q, %v)", out, clipped)
	}
	// Multibyte boundary: a max that cuts into the middle of a 3-byte character advances to
	// the next rune boundary.
	out, clipped = clipOutputTail("あいう", 4) // the last 4 bytes = the whole う plus 1 byte of い
	if !clipped || out != sessionOutputClipNote+"う" {
		t.Fatalf("rune boundary: (%q, %v)", out, clipped)
	}
	// Advancing may drop everything, which must still not break (marker only).
	out, clipped = clipOutputTail("ああ", 2)
	if !clipped || out != sessionOutputClipNote {
		t.Fatalf("all-dropped: (%q, %v)", out, clipped)
	}
}

// opencode's managed driver is registered — /input must reach the ThreadHandle (502
// runtime_failed when no runtime can start) rather than tmux's not_running.
func TestHandleSessionInputManagedOpencodeNeedsRuntime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	t.Setenv("AF_OPENCODE_SERVE_DISABLE", "1")
	const name = "input_managed_oc"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode, Driver: session.DriverManaged})

	rec := postInput(t, name, `{"prompt":"x"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "runtime_failed") {
		t.Fatalf("status = %d, body = %s, want 502 runtime_failed (not 409 not_running)", rec.Code, rec.Body.String())
	}
}

// The first instruction from the launch modal arrives with when_ready: rather than typing it
// synchronously from here, it is handed to the delivery loop (deliverInitialPrompt), which
// waits until the CLI has drawn its composer. The point is that this runs even when the
// Console mirror is not up, so a call arriving before tmux exists must not fail with
// not_running.
func TestHandleSessionInputWhenReadyDefersDelivery(t *testing.T) {
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	stdinPath := filepath.Join(bin, "tmux.stdin")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%9\n' ;;
  capture-pane) printf 'ready\nmedium · ~/repos\n' ;;
  load-buffer) /bin/cat > "$TMUX_TEST_STDIN" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("TMUX_TEST_STDIN", stdinPath)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	// The delivery goroutine keeps writing session status under HOME after the second Enter
	// this test waits for; join it before the temp dirs go (#3421). Registered after the
	// Setenv calls, so it runs first.
	t.Cleanup(WaitInitialDeliveries)

	// An unknown session name fails immediately rather than waiting: the delivery loop would
	// just sit there silently for 30 seconds.
	if rec := postInput(t, "no_such_session", `{"prompt":"x","when_ready":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown session: status = %d, body = %s, want 404", rec.Code, rec.Body.String())
	}

	// It cannot be combined with other options that carry delivery semantics, each of which has
	// its own delivery contract.
	const name = "launch_when_ready"
	// codex is used so that delivery confirmation (a claude-only transcript snapshot) does not run.
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex})
	if rec := postInput(t, name, `{"prompt":"x","when_ready":true,"report_to":"conv1"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("report_to: status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}
	if rec := postInput(t, name, `{"keys":["Enter"],"when_ready":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("keys: status = %d, body = %s, want 400", rec.Code, rec.Body.String())
	}

	rec := postInput(t, name, `{"prompt":"最初の指示","when_ready":true}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s, want 202", rec.Code, rec.Body.String())
	}
	// 202 means accepted, not typed - the actual typing happens inside the delivery loop.
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(logPath)
		// Two Enters: the submit and typeInitialPrompt's nudge 900ms later. Returning on the
		// first left the nudge to run after PATH was restored, and it pressed Enter in pane %9
		// of the workspace's own tmux server (caught by testguard).
		if strings.Count(string(b), "send-keys -t %9 Enter") >= 2 {
			if got, _ := os.ReadFile(stdinPath); string(got) != "最初の指示" {
				t.Fatalf("pasted text = %q, want the prompt", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("prompt was never delivered; tmux commands = %s", b)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A prompt that starts with "-" ("--account …", a "- item" bullet) was parsed by tmux as a
// send-keys flag and failed with "invalid flag --", so it never reached the pane. Only a real
// tmux does that parsing, so this drives one instead of the argument-logging fake.
func TestTypePromptTextSendsLeadingDashLiterally(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	isolateAgentState(t)
	const name = "dash_prompt"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	tn := session.TmuxName(name)
	if out, err := tmuxx.Cmd("new-session", "-d", "-s", tn, "-x", "200", "-y", "50", "cat").CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v\n%s", err, out)
	}
	for _, text := range []string{"--account foo", "- item"} {
		if err := typePromptText(name, tn, text, nil); err != nil {
			t.Fatalf("typePromptText(%q): %v", text, err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(tmuxx.CapturePane(tn), text) {
			if time.Now().After(deadline) {
				t.Fatalf("pane never showed %q:\n%s", text, tmuxx.CapturePane(tn))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// A line break in a literal send-keys stream is an Enter, so a multi-line (or long) claude
// prompt would be submitted line by line (suspected cause of issue #2195, unconfirmed live).
// Such prompts must go in as one bracketed paste carrying the whole text, while a short
// single-line prompt keeps the literal-key path.
func TestTypeLineAndSubmitClaudePastesMultilineAndLongPrompts(t *testing.T) {
	envelope := "[agent-fleet:peer from=child intent=report reply=when-needed] "
	cases := []struct {
		name, text, want string // want = what must reach load-buffer; "" = literal keys
		typed            string // the literal keys when they differ from text
	}{
		{"short single line", "こんにちは", "", ""},
		{"multi line", envelope + "1行目\n2行目", envelope + "1行目\n2行目", ""},
		{"crlf becomes one LF", "a\r\nb", "a\nb", ""},
		{"just under the threshold", strings.Repeat("a", claude.PasteMinBytes-1), "", ""},
		{"at the threshold", strings.Repeat("a", claude.PasteMinBytes), strings.Repeat("a", claude.PasteMinBytes), ""},
		{"long multi line", envelope + strings.Repeat("レビュー結果: bundle には問題あり\n", 400),
			envelope + strings.Repeat("レビュー結果: bundle には問題あり\n", 400), ""},
		// claude holds a prompt it removed a bidi control from until a second Enter (#3375).
		{"held bidi control removed from a paste", "a\u200eb\r\n| x\u2066 |", "ab\n| x |", ""},
		{"held bidi control removed from literal keys", "a\u200fb", "", "ab"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withTempHome(t)
			bin := t.TempDir()
			logPath := filepath.Join(bin, "tmux.log")
			stdinPath := filepath.Join(bin, "tmux.stdin")
			script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  load-buffer) /bin/cat > "$TMUX_TEST_STDIN" ;;
esac
`
			if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("TMUX_TEST_LOG", logPath)
			t.Setenv("TMUX_TEST_STDIN", stdinPath)
			t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
			t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
			const name = "claude_paste"
			session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})

			if err := typeLineAndSubmit(name, "%7", tc.text); err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(logPath)
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			const paneCheck = "capture-pane -p -t %7"
			if tc.want == "" {
				typed := tc.text
				if tc.typed != "" {
					typed = tc.typed
				}
				want := []string{"send-keys -t %7 -l -- " + typed, paneCheck, "send-keys -t %7 Enter"}
				if strings.Join(lines, "\n") != strings.Join(want, "\n") {
					t.Fatalf("tmux = %q, want %q", lines, want)
				}
				return
			}
			if len(lines) != 4 {
				t.Fatalf("want load-buffer, paste-buffer, pane check, Enter; tmux = %q", lines)
			}
			load := strings.Fields(lines[0])
			if len(load) != 4 || load[0] != "load-buffer" || load[1] != "-b" || load[3] != "-" {
				t.Fatalf("load-buffer argv = %q", lines[0])
			}
			if want := "paste-buffer -p -d -b " + load[2] + " -t %7"; lines[1] != want {
				t.Fatalf("paste argv = %q, want %q", lines[1], want)
			}
			if lines[2] != paneCheck || lines[3] != "send-keys -t %7 Enter" {
				t.Fatalf("check and submit = %q", lines[2:])
			}
			if got, _ := os.ReadFile(stdinPath); string(got) != tc.want {
				t.Fatalf("pasted %d bytes, want %d (head %.40q)", len(got), len(tc.want), got)
			}
		})
	}
}

// injectSessionPrompt passes a failure from before anything was typed through as it is, so the
// Agent notices that retry it do not take it for one that may have landed.
func TestInjectSessionPromptKeepsANotTypedFailureRetryable(t *testing.T) {
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1" in
  list-panes) echo "1 %7" ;;
  load-buffer) /bin/cat > /dev/null; exit 1 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	name := "inject_notyped"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex})
	err := injectSessionPrompt(name, "first line\nsecond line", agents.Origin{Kind: agents.OriginNotice})
	if err == nil || !errors.Is(err, errPromptNotTyped) || errors.Is(err, errInjectTyped) {
		t.Fatalf("inject with a failed load = %v, want errPromptNotTyped and not errInjectTyped", err)
	}
}
