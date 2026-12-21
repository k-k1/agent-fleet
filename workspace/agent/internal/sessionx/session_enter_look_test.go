package sessionx

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// enterLookFake is a tmux stub for pane %7 that logs every call and answers capture-pane with the
// frame last set. A dialog opens inside the wait between the text and the Enter (submitPause), so
// a look made before that wait does not see it.
type enterLookFake struct {
	t       *testing.T
	logPath string
	frame   string
	// openDialog makes the wait open the dialog; dialog reports that it is open.
	openDialog atomic.Bool
	dialog     atomic.Bool
	// onPause runs inside the wait, after the dialog opened.
	onPause func()
}

func newEnterLookFake(t *testing.T) *enterLookFake {
	t.Helper()
	withTempHome(t)
	bin := t.TempDir()
	f := &enterLookFake{t: t, logPath: filepath.Join(bin, "tmux.log"), frame: filepath.Join(bin, "frame")}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) printf '%s' "$3" > "$TMUX_TEST_LOG.target"; exit 0 ;;
  list-panes)
    # -a is the launch read of a send's boot wait: the session as the last has-session named it.
    if [ "$2" = -a ]; then printf '%%7 11 1 100 %s\n' "$(/usr/bin/cut -c2- "$TMUX_TEST_LOG.target")"; else printf '1 %%7\n'; fi ;;
  capture-pane) /bin/cat "$TMUX_TEST_FRAME" 2>/dev/null || printf '\n' ;;
  load-buffer) /bin/cat > /dev/null ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", f.logPath)
	t.Setenv("TMUX_TEST_FRAME", f.frame)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	prevBlocker, prevCapture, prevLook, prevPause := enterBlocker, captureBootPane, enterLookTimeout, submitPause
	t.Cleanup(func() {
		enterBlocker, captureBootPane, enterLookTimeout, submitPause = prevBlocker, prevCapture, prevLook, prevPause
	})
	submitPause = func(d time.Duration) {
		if f.openDialog.Load() {
			f.dialog.Store(true)
		}
		if f.onPause != nil {
			f.onPause()
		}
		prevPause(d)
	}
	return f
}

func (f *enterLookFake) setFrame(s string) {
	f.t.Helper()
	if err := os.WriteFile(f.frame, []byte(s), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *enterLookFake) logged() string {
	b, _ := os.ReadFile(f.logPath)
	return string(b)
}

func (f *enterLookFake) typed() bool {
	l := f.logged()
	return strings.Contains(l, "send-keys -t %7 -l") || strings.Contains(l, "paste-buffer")
}

func (f *enterLookFake) entered() bool { return strings.Contains(f.logged(), "send-keys -t %7 Enter") }

const connectorSignInFrame = `────────────────────────────────────────
 Sign in to claude.ai Example CRM?

 Sign in with your browser. Claude then continues your request here.

 ❯ Yes, sign in
   Not now

 enter to confirm · esc to continue without claude.ai Example CRM
`

func TestClaudeConnectorSignInTerminalShapes(t *testing.T) {
	f := newEnterLookFake(t)
	for _, tc := range []struct {
		name  string
		frame string
		want  string
	}{
		{"missing selection indicator", strings.Replace(connectorSignInFrame, "❯ ", "", 1), "connector_sign_in"},
		{"two selection indicators", strings.Replace(connectorSignInFrame, "   Not now", " ❯ Not now", 1), "connector_sign_in"},
		{"question mark in the name", strings.ReplaceAll(connectorSignInFrame, "Example CRM", "Example? CRM"), "connector_sign_in"},
		{"different name in footer", strings.Replace(connectorSignInFrame, "without claude.ai Example CRM", "without claude.ai Other", 1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.setFrame(tc.frame)
			if state, _ := sessionTerminalState("connector_sign_in"); state != tc.want {
				t.Errorf("terminal state = %q, want %q", state, tc.want)
			}
		})
	}
}

func TestClaudeConnectorSignInBlocksFreeText(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "connector_sign_in"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	f.setFrame(connectorSignInFrame)
	if state, _ := sessionTerminalState(name); state != "connector_sign_in" {
		t.Fatalf("terminal state = %q, want connector_sign_in", state)
	}
	rec := postInput(t, name, `{"prompt":"a reply"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "connector_sign_in_pending") || f.typed() || f.entered() {
		t.Fatalf("sent behind a sign-in menu: %d %s, tmux %q", rec.Code, rec.Body.String(), f.logged())
	}
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errInjectDecisionPending) || f.typed() || f.entered() {
		t.Fatalf("notice behind a sign-in menu: %v, tmux %q", err, f.logged())
	}
	// A dismissed menu in scrollback followed by the composer must not block the next send.
	f.setFrame(connectorSignInFrame + "────────────────────────────────────────\n❯ \n────────────────────────────────────────\n")
	if state, _ := sessionTerminalState(name); state != "" {
		t.Fatalf("dismissed terminal state = %q", state)
	}
	rec = postInput(t, name, `{"prompt":"a reply"}`)
	if rec.Code != http.StatusOK || !f.typed() || !f.entered() {
		t.Fatalf("free composer: %d %s, tmux %q", rec.Code, rec.Body.String(), f.logged())
	}
}

func TestClaudeConnectorSignInBlocksEnterAfterTyping(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "connector_sign_in_late"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	f.onPause = func() { f.setFrame(connectorSignInFrame) }
	rec := postInput(t, name, `{"prompt":"a reply"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prompt_left_in_box") || !f.typed() || f.entered() {
		t.Fatalf("late sign-in menu: %d %s, tmux %q", rec.Code, rec.Body.String(), f.logged())
	}
}

// A dialog the stored state reports only once it opened during the wait before the Enter (a
// background subagent's permission prompt) gets no Enter: the send answers prompt_left_in_box,
// not the dialog's code, since the text was typed and may wait behind it.
func TestSendSkipsTheEnterForADialogOpenedWhileTyping(t *testing.T) {
	for _, dialog := range []bool{true, false} {
		name := map[bool]string{true: "enterlook_dialog", false: "enterlook_free"}[dialog]
		t.Run(name, func(t *testing.T) {
			f := newEnterLookFake(t)
			session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
			f.openDialog.Store(dialog)
			var looks atomic.Int32
			enterBlocker = func(string, string) string {
				looks.Add(1)
				if f.dialog.Load() {
					return "permission"
				}
				return ""
			}
			rec := postInput(t, name, `{"prompt":"a reply"}`)
			if !f.typed() {
				t.Fatalf("the text was not typed: %q", f.logged())
			}
			if looks.Load() == 0 {
				t.Fatal("the stored state was not read again before the Enter")
			}
			if !dialog {
				if rec.Code != http.StatusOK || !f.entered() {
					t.Fatalf("a free composer: %d %s, tmux %q; want 200 and an Enter", rec.Code, rec.Body.String(), f.logged())
				}
				return
			}
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prompt_left_in_box") {
				t.Fatalf("status = %d, body = %s, want 409 prompt_left_in_box", rec.Code, rec.Body.String())
			}
			if f.entered() {
				t.Fatalf("an Enter went to the dialog: %q", f.logged())
			}
		})
	}
}

// A memo send (/turn with confirm_submit) to claude is typed by its own path, which looks again
// too, and does not go on to wait for a user turn.
func TestConfirmedClaudeTurnSkipsTheEnterForADialogOpenedWhileTyping(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "enterlook_confirm"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	rule := strings.Repeat("─", 40)
	f.setFrame(rule + "\n❯ \n" + rule + "\n  ⏸ manual mode on · ← for agents\n")
	f.openDialog.Store(true)
	enterBlocker = func(string, string) string {
		if f.dialog.Load() {
			return "permission"
		}
		return ""
	}
	prevWindow := claudeSubmitWindow
	claudeSubmitWindow = 5 * time.Second
	t.Cleanup(func() { claudeSubmitWindow = prevWindow })
	start := time.Now()
	rec := postTurn(t, name, `{"op":"start","prompt":"a memo","confirm_submit":true}`)
	if !f.typed() {
		t.Fatalf("the text was not typed: %d %s, tmux %q", rec.Code, rec.Body.String(), f.logged())
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prompt_left_in_box") {
		t.Fatalf("status = %d, body = %s, want 409 prompt_left_in_box", rec.Code, rec.Body.String())
	}
	if f.entered() {
		t.Fatalf("an Enter went to the dialog: %q", f.logged())
	}
	if took := time.Since(start); took >= claudeSubmitWindow {
		t.Fatalf("the send took %v: it waited for a user turn after refusing the Enter", took)
	}
}

// A kind whose modal is drawn only on the pane (opencode's permission prompt) is read there too.
func TestSendSkipsTheEnterForAPaneDialogOpenedWhileTyping(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "enterlook_oc"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode})
	idle, err := os.ReadFile("../agents/opencode/testdata/pane-idle.txt")
	if err != nil {
		t.Fatal(err)
	}
	perm, err := os.ReadFile("../agents/opencode/testdata/pane-permission.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.setFrame(string(idle))
	f.onPause = func() { f.setFrame(string(perm)) }
	enterBlocker = func(string, string) string { return "" }
	rec := postInput(t, name, `{"prompt":"a reply"}`)
	if !f.typed() {
		t.Fatalf("the text was not typed: %d %s, tmux %q", rec.Code, rec.Body.String(), f.logged())
	}
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prompt_left_in_box") {
		t.Fatalf("status = %d, body = %s, want 409 prompt_left_in_box", rec.Code, rec.Body.String())
	}
	if f.entered() {
		t.Fatalf("an Enter went to the dialog: %q", f.logged())
	}
}

// A kind whose modal probe reads live sources is not judged by them once the text is in: kiro's
// reads a typed prompt naming "requires approval" in its composer as an approval panel, and the
// send has to go as it did before the look.
func TestSendDoesNotTakeTypedTextForAProbedDialog(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "enterlook_kiro"
	const prompt = "Explain why this command requires approval."
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindKiro})
	f.setFrame("> ask a question or describe a task\n")
	f.onPause = func() { f.setFrame("> " + prompt + "\n") }
	rec := postInput(t, name, `{"prompt":"`+prompt+`"}`)
	if rec.Code != http.StatusOK || !f.entered() {
		t.Fatalf("status = %d, body = %s, tmux %q; want 200 and an Enter", rec.Code, rec.Body.String(), f.logged())
	}
}

// storedDialog reads claude's stored state, which its hooks write when a dialog opens.
func TestStoredDialogReadsTheStatusStore(t *testing.T) {
	newEnterLookFake(t)
	const name = "stored_claude"
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	status.Persist(session.UUID(dir, name), "permission")
	if got := storedDialog(name, ""); got != "permission" {
		t.Errorf("storedDialog = %q, want permission", got)
	}
}

// injectSessionPrompt reports such a send as typed (errInjectTyped), never as retryable: a retry
// would put a second copy after the first.
func TestInjectSessionPromptSkipsTheEnterForADialogOpenedWhileTyping(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "enterlook_inject"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	f.openDialog.Store(true)
	enterBlocker = func(string, string) string {
		if f.dialog.Load() {
			return "permission"
		}
		return ""
	}
	err := injectSessionPrompt(name, "a reply", agents.Origin{})
	if !f.typed() {
		t.Fatalf("the text was not typed: %v, tmux %q", err, f.logged())
	}
	if !errors.Is(err, errInjectTyped) || errors.Is(err, errPromptNotTyped) {
		t.Fatalf("inject = %v, want errInjectTyped and not errPromptNotTyped", err)
	}
	if f.entered() {
		t.Fatalf("an Enter went to the dialog: %q", f.logged())
	}
}

// A stored state that does not answer in time is no evidence of a dialog: the Enter goes, as it
// did before the look existed, and the look waits no longer than its bound.
func TestSendPressesTheEnterWhenTheLookDoesNotAnswer(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "enterlook_slow"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	enterLookTimeout = 50 * time.Millisecond
	f.openDialog.Store(true)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	enterBlocker = func(string, string) string {
		if f.dialog.Load() {
			// Answers long after the bound, so that a look that waited for it fails here
			// rather than hangs.
			select {
			case <-release:
			case <-time.After(2 * time.Second):
			}
			return "permission"
		}
		return ""
	}
	start := time.Now()
	rec := postInput(t, name, `{"prompt":"a reply"}`)
	if rec.Code != http.StatusOK || !f.entered() {
		t.Fatalf("a look that never answered: %d %s, tmux %q; want 200 and an Enter", rec.Code, rec.Body.String(), f.logged())
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the send took %v; the look's bound is %v", took, enterLookTimeout)
	}
}

// A plan rejected long enough ago is judged again by its decision once the text is in, not by its
// screen nor its payload: the session's active pane is no longer the one the guard read (another
// pane selected, or a capture that fails), or a /messages poll is sweeping the decided plan in
// steps (its payload, the permission prompt it masked, then the state). The reply still goes. A
// permission prompt recorded after the rejection, or a new plan, refuses.
func TestReplyAfterAPlanRejectionLooksAgainByItsDecision(t *testing.T) {
	for _, c := range []struct {
		name     string
		prompted bool // ExitPlanMode's own permission_prompt wrote state=permission
		during   func(t *testing.T, sid string, show func(string))
		sent     bool
	}{
		{"pane switched", false, func(_ *testing.T, _ string, show func(string)) { show("$ \n") }, true},
		{"capture failed", false, func(_ *testing.T, _ string, show func(string)) { show("") }, true},
		{"plan payload swept", false, func(_ *testing.T, sid string, _ func(string)) { status.RemovePendingPlan(sid) }, true},
		{"prompted, plan payload swept", true, func(_ *testing.T, sid string, _ func(string)) { status.RemovePendingPlan(sid) }, true},
		{"prompted, both payloads swept", true, func(_ *testing.T, sid string, _ func(string)) {
			status.RemovePendingPlan(sid)
			status.RemovePendingPermission(sid)
		}, true},
		{"new permission prompt", false, func(t *testing.T, sid string, _ func(string)) {
			feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"Bash"}`)
		}, false},
		{"new plan", false, func(t *testing.T, sid string, _ func(string)) {
			feedStatusHook(t, "plan", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode","tool_use_id":"toolu_2","tool_input":{"plan":"# Plan 2"}}`)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			keys, show := dialogPane(t)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			if c.prompted {
				feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
			} else {
				clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok)
			}
			show(composerFrame)
			ageDialog(t, sid)
			recordRejection(t, sid, "toolu_1", time.Now().Add(-5*time.Second))
			prev := submitPause
			t.Cleanup(func() { submitPause = prev })
			submitPause = func(d time.Duration) { c.during(t, sid, show); prev(d) }

			before := len(keys())
			err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember})
			got := keys()[before:]
			if c.sent {
				if err != nil || len(got) != 2 || got[1] != "send-keys -t %3 Enter" {
					t.Fatalf("reply = %v, keys %q; want it typed and submitted", err, got)
				}
				return
			}
			if !errors.Is(err, errInjectTyped) || len(got) != 1 {
				t.Fatalf("reply = %v, keys %q; want it typed, no Enter, errInjectTyped", err, got)
			}
		})
	}
}

// The pane read has a deadline of its own: a stored state that does not answer does not keep an
// opencode permission prompt on the target pane from refusing the Enter.
func TestPaneDialogIsReadAfterASlowStoredState(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "enterlook_ocslow"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode})
	idle, err := os.ReadFile("../agents/opencode/testdata/pane-idle.txt")
	if err != nil {
		t.Fatal(err)
	}
	perm, err := os.ReadFile("../agents/opencode/testdata/pane-permission.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.setFrame(string(idle))
	f.onPause = func() { f.setFrame(string(perm)) }
	f.openDialog.Store(true)
	enterLookTimeout = 200 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	enterBlocker = func(string, string) string {
		if f.dialog.Load() {
			select {
			case <-release:
			case <-time.After(2 * time.Second):
			}
		}
		return ""
	}
	rec := postInput(t, name, `{"prompt":"a reply"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "prompt_left_in_box") || f.entered() {
		t.Fatalf("status = %d, body = %s, tmux %q; want 409 prompt_left_in_box and no Enter", rec.Code, rec.Body.String(), f.logged())
	}
}

// /input carries the plan its own look passed to the look before the Enter as well.
func TestInputReplyAfterAPlanRejectionLooksAgainByItsDecision(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys, show := dialogPane(t)
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok)
	show(composerFrame)
	ageDialog(t, sid)
	recordRejection(t, sid, "toolu_1", time.Now().Add(-5*time.Second))
	prev := submitPause
	t.Cleanup(func() { submitPause = prev })
	submitPause = func(d time.Duration) { status.RemovePendingPlan(sid); prev(d) }

	before := len(keys())
	rec := postInput(t, m.Name, `{"prompt":"use tabs instead"}`)
	got := keys()[before:]
	if rec.Code != http.StatusOK || len(got) != 2 || got[1] != "send-keys -t %3 Enter" {
		t.Fatalf("reply = %d %s, keys %q; want it typed and submitted", rec.Code, rec.Body.String(), got)
	}
}

// rejectedPlanReply sets up a plan rejected long enough ago that a reply is free, with the main
// composer on screen; prompted adds ExitPlanMode's own permission_prompt (state=permission).
func rejectedPlanReply(t *testing.T, prompted bool) (m session.Meta, sid string, keys func() []string, show func(string)) {
	t.Helper()
	m, sid = planFileEnv(t, "")
	keys, show = dialogPane(t)
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	if prompted {
		feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
	} else {
		clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok)
	}
	show(composerFrame)
	ageDialog(t, sid)
	recordRejection(t, sid, "toolu_1", time.Now().Add(-5*time.Second))
	return m, sid, keys, show
}

// sweepPlan does what a /messages poll does to a decided plan: its payload, the permission prompt
// it masked, and with all, the state.
func sweepPlan(sid string, all bool) {
	status.RemovePendingPlan(sid)
	status.RemovePendingPermission(sid)
	if all {
		status.Remove(sid)
	}
}

// A sweep that finishes between the look's read of the stored state and its judgement of the plan
// leaves no dialog: the reply goes.
func TestReplyGoesWhenASweepFinishesInsideTheLook(t *testing.T) {
	for _, prompted := range []bool{false, true} {
		t.Run(map[bool]string{false: "rejected", true: "prompted"}[prompted], func(t *testing.T) {
			m, sid, keys, _ := rejectedPlanReply(t, prompted)
			prev := enterStoredState
			t.Cleanup(func() { enterStoredState = prev })
			enterStoredState = func(name string) string {
				st := prev(name)
				if st == "" {
					t.Error("the stored state read free before the sweep: the case is not set up")
				}
				sweepPlan(sid, true)
				return st
			}
			before := len(keys())
			err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember})
			if got := keys()[before:]; err != nil || len(got) != 2 || got[1] != "send-keys -t %3 Enter" {
				t.Fatalf("reply = %v, keys %q; want it typed and submitted", err, got)
			}
		})
	}
}

// A sweep that takes the plan's payload right after the guard's dialog check, before any later
// read of it, leaves the send still knowing which plan it looked past: the reply goes, through
// the chat bridge and through /input.
func TestReplyKeepsThePlanItsGuardLookedPast(t *testing.T) {
	for _, via := range []string{"inject", "input"} {
		t.Run(via, func(t *testing.T) {
			m, sid, keys, _ := rejectedPlanReply(t, false)
			prev := guardBlocker
			t.Cleanup(func() { guardBlocker = prev })
			guardBlocker = func(name string) string {
				st := prev(name)
				sweepPlan(sid, false) // the payload goes, the plan state stays
				return st
			}
			before := len(keys())
			var err error
			if via == "inject" {
				err = injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember})
			} else if rec := postInput(t, m.Name, `{"prompt":"use tabs instead"}`); rec.Code != http.StatusOK {
				err = errors.New(rec.Body.String())
			}
			if got := keys()[before:]; err != nil || len(got) != 2 || got[1] != "send-keys -t %3 Enter" {
				t.Fatalf("reply = %v, keys %q; want it typed and submitted", err, got)
			}
		})
	}
}

// A state written between the look's read of the plan's state and the read of its time (a Stop
// hook's idle as the turn ends) dates nothing: a free state lets the reply go, a new dialog's
// state still refuses it.
func TestReplyJudgesThePlanStateByOneRecord(t *testing.T) {
	for _, c := range []struct {
		state string
		sent  bool
	}{{"idle", true}, {"permission", false}} {
		for _, prompted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/prompted=%v", c.state, prompted), func(t *testing.T) {
				m, _, keys, _ := rejectedPlanReply(t, prompted)
				var typed, wrote atomic.Bool
				prevPause, prevAt := submitPause, planStateAt
				t.Cleanup(func() { submitPause, planStateAt = prevPause, prevAt })
				submitPause = func(d time.Duration) { typed.Store(true); prevPause(d) }
				planStateAt = func(sid string) (time.Time, bool) {
					if typed.Load() && wrote.CompareAndSwap(false, true) {
						status.Persist(sid, c.state)
					}
					return prevAt(sid)
				}
				before := len(keys())
				err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember})
				got := keys()[before:]
				if !wrote.Load() {
					t.Fatal("the look never read the plan state's time: the case is not set up")
				}
				if c.sent {
					if err != nil || len(got) != 2 || got[1] != "send-keys -t %3 Enter" {
						t.Fatalf("reply = %v, keys %q; want it typed and submitted", err, got)
					}
					return
				}
				if !errors.Is(err, errInjectTyped) || len(got) != 1 {
					t.Fatalf("reply = %v, keys %q; want it typed, no Enter, errInjectTyped", err, got)
				}
			})
		}
	}
}
