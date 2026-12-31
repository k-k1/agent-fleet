package sessionx

// An Agent notice goes through injectSessionPrompt, and the guards /input applies to the same
// pane are applied there, once for every notice caller (watch, background-wake, stalled-tree,
// shared-copy): the composer guards, the ambiguous Enter, and the stop-after-turn arm.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

var noticeOrigin = agents.Origin{Kind: agents.OriginNotice}

// noticePane writes a Terminal claude session behind the fake tmux and returns the tmux log.
func noticePane(t *testing.T, name string) string {
	t.Helper()
	logPath := fakeTmux(t)
	if err := os.WriteFile(logPath, nil, 0o644); err != nil { // a refusal before any tmux call
		t.Fatal(err)
	}
	old := reclaimSleep
	reclaimSleep = func(time.Duration) {}
	t.Cleanup(func() { reclaimSleep = old })
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	return logPath
}

// stubNoticePane makes the pane what pane returns. Marking the session stranded makes the composer
// guards read it, so pane also runs inside the terminal lock, after the first look at the state.
func stubNoticePane(t *testing.T, pane func() string) {
	t.Helper()
	old := reclaimCapture
	reclaimCapture = func(string) string { return pane() }
	t.Cleanup(func() { reclaimCapture = old })
	t.Cleanup(clearStrandedPrompts)
}

func typed(t *testing.T, logPath string) string {
	t.Helper()
	return strings.Join(sendKeysLines(t, logPath), ",")
}

// A notice never types while a stop holds the pane; past the wait it is refused, untyped, with
// an error every notice caller retries.
func TestNoticeRefusedWhileAStopHoldsThePane(t *testing.T) {
	name := "notice_stop_held"
	logPath := noticePane(t, name)
	unlock, ok := lockTerminal(name, stopLockWait)
	if !ok {
		t.Fatal("lock")
	}
	defer unlock()
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errInjectStopInProgress) {
		t.Fatalf("inject = %v, want errInjectStopInProgress", err)
	}
	if got := typed(t, logPath); got != "" {
		t.Fatalf("typed while a stop held the pane: %v", got)
	}
}

// A box a stop left holding text refuses the notice instead of taking it as a suffix (the two
// would run as one prompt); once the box reads empty the notice goes out.
func TestNoticeRefusedWhileAStoppedPromptIsLeftInTheBox(t *testing.T) {
	name := "notice_stranded"
	logPath := noticePane(t, name)
	pane := rule + "\n❯ [Pasted text #1 +50 lines]\n" + rule + "\n"
	stubNoticePane(t, func() string { return pane })
	strandedPrompts.Store(name, struct{}{})
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errInjectPromptInBox) {
		t.Fatalf("inject = %v, want errInjectPromptInBox", err)
	}
	if got := typed(t, logPath); got != "" {
		t.Fatalf("typed after the stranded prompt: %v", got)
	}
	if got := classifyNoticeErr(errInjectPromptInBox, session.Meta{Kind: session.KindClaude}, session.MetaOK); got != noticeRetry {
		t.Fatalf("shared-copy outcome = %v, want retry", got)
	}
	pane = paneEmpty
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("inject with an empty box = %v", err)
	}
	if got := typed(t, logPath); !strings.Contains(got, "a watch fired") {
		t.Fatalf("keys = %v, want the notice typed", got)
	}
}

// A stopped prompt that came back into the box late may exist nowhere else (the transcript did
// not have it yet). An automatic send never erases it: it is refused, no key goes out, and the
// entry stays for the member's own next send to settle.
func TestNoticeNeverErasesALateRestoredPrompt(t *testing.T) {
	name := "notice_late"
	logPath := noticePane(t, name)
	old := interruptedPrompt
	interruptedPrompt = func(session.Meta) string { return "" }
	t.Cleanup(func() { interruptedPrompt = old })
	stubNoticePane(t, func() string { return paneRestored })
	t.Cleanup(func() { lateWatch.Delete(name) })
	armLateWatch(name, "%7", "SLOW 再レビュー")
	for _, o := range []agents.Origin{noticeOrigin, {Kind: agents.OriginDiscord}, {Kind: agents.OriginAutoResume}} {
		if err := injectSessionPrompt(name, "go on", o); !errors.Is(err, errInjectPromptInBox) {
			t.Fatalf("%s: inject = %v, want errInjectPromptInBox", o.Kind, err)
		}
	}
	if got := typed(t, logPath); got != "" {
		t.Fatalf("keys = %v, want none (no Escape erased the box)", got)
	}
	if _, kept := lateWatch.Load(name); !kept {
		t.Fatal("the late-restore entry was consumed by an automatic send")
	}
}

// failingTmux is a fake tmux whose send-keys fails: on the Enter only (the text went out) or on
// every call, and with msg on stderr.
func failingTmux(t *testing.T, enterOnly bool, msg string) string {
	t.Helper()
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	cond := `true`
	if enterOnly {
		cond = `[ "$last" = Enter ]`
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%7\n' ;;
  capture-pane) printf '\n' ;;
  load-buffer) /bin/cat > /dev/null ;;
  send-keys) for a; do last="$a"; done; if ` + cond + `; then echo "$FAIL_MSG" >&2; exit 1; fi ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("FAIL_MSG", msg)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	isolateAgentConfigDirs(t)
	return logPath
}

// An Enter that fails after the text went out may have landed. A notice counts it as sent, so
// no caller retries it into a second copy, and leaves the turn state alone (the Enter may not
// have landed, and no turn end would ever clear a working mark); the chat bridge still hears
// errInjectTyped.
func TestNoticeCountsAFailedEnterAsSent(t *testing.T) {
	failingTmux(t, true, "server exited unexpectedly")
	name := "notice_enter_failed"
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude}
	session.WriteMeta(m)
	sid := session.UUID(m.Dir, name)
	status.PersistRev(sid, "idle")
	before, _ := status.Read(sid)
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("notice inject = %v, want nil (counted as sent)", err)
	}
	if after, _ := status.Read(sid); after.State != before.State || after.Rev != before.Rev {
		t.Fatalf("status after = %+v, want unchanged %+v", after, before)
	}
	if err := injectSessionPrompt(name, "go on", agents.Origin{Kind: agents.OriginDiscord}); !errors.Is(err, errInjectTyped) {
		t.Fatalf("bridge inject = %v, want errInjectTyped", err)
	}
}

// A pane that is gone takes nothing: the failure is errPromptNotTyped, which every notice caller
// retries, whether tmux refused the text itself or the Enter after it.
func TestNoticeRetriesWhenThePaneIsGone(t *testing.T) {
	for _, enterOnly := range []bool{false, true} {
		logPath := failingTmux(t, enterOnly, "can't find pane: %7")
		name := "notice_pane_gone"
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
		err := injectSessionPrompt(name, "a watch fired", noticeOrigin)
		if !errors.Is(err, errPromptNotTyped) || errors.Is(err, errInjectTyped) {
			t.Fatalf("enterOnly=%v: inject = %v, want errPromptNotTyped", enterOnly, err)
		}
		if got := typed(t, logPath); got == "" {
			t.Fatalf("enterOnly=%v: no send-keys was attempted", enterOnly)
		}
	}
}

// A pending dialog that appears while the send waits for the pane (a send that held it started a
// turn that is now asking for permission) refuses the send under the lock, before any key: typed
// text would be swallowed by the dialog and the Enter would allow it.
func TestInjectReadsTheDialogAgainUnderTheLock(t *testing.T) {
	for _, o := range []agents.Origin{noticeOrigin, {Kind: agents.OriginDiscord}} {
		name := "inject_dialog_race"
		logPath := noticePane(t, name)
		m, _ := session.ReadMeta(name)
		stubNoticePane(t, func() string {
			status.PersistRev(session.UUID(m.Dir, name), "permission")
			return paneEmpty
		})
		strandedPrompts.Store(name, struct{}{})
		if err := injectSessionPrompt(name, "go on", o); !errors.Is(err, errInjectDecisionPending) {
			t.Fatalf("%s: inject = %v, want errInjectDecisionPending", o.Kind, err)
		}
		if got := typed(t, logPath); got != "" {
			t.Fatalf("%s: typed into the dialog: %v", o.Kind, got)
		}
	}
}

func armStop(t *testing.T, name string, at time.Time) {
	t.Helper()
	if _, ok := UpdateSessionMeta(name, func(m *session.Meta) bool {
		m.StopAfterTurnAt = at.Format(time.RFC3339)
		return true
	}); !ok {
		t.Fatal("arm")
	}
}

func stopArm(name string) string {
	m, _ := session.ReadMeta(name)
	return m.StopAfterTurnAt
}

// A live arm refuses a notice, untyped, and leaves the arm in place; the member's own reply
// still supersedes it, as typed work always did.
func TestNoticeRefusedWhileArmedToStop(t *testing.T) {
	name := "notice_armed"
	logPath := noticePane(t, name)
	armStop(t, name, time.Now())
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errInjectStopArmed) {
		t.Fatalf("inject = %v, want errInjectStopArmed", err)
	}
	if got := typed(t, logPath); got != "" {
		t.Fatalf("typed into an armed session: %v", got)
	}
	if stopArm(name) == "" {
		t.Fatal("the notice released the arm")
	}
	if err := injectSessionPrompt(name, "go on", agents.Origin{Kind: agents.OriginDiscord}); err != nil {
		t.Fatalf("bridge inject = %v", err)
	}
	if stopArm(name) != "" {
		t.Fatal("the member's reply did not release the arm")
	}
}

// An arm set while the notice waits for the pane or while the box is captured (the capture can
// itself wait) is read after that capture, and the notice is refused before any key.
func TestNoticeRefusedByAnArmSetWhileItWaits(t *testing.T) {
	name := "notice_arm_race"
	logPath := noticePane(t, name)
	stubNoticePane(t, func() string {
		armStop(t, name, time.Now())
		return paneEmpty
	})
	strandedPrompts.Store(name, struct{}{})
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errInjectStopArmed) {
		t.Fatalf("inject = %v, want errInjectStopArmed", err)
	}
	if got := typed(t, logPath); got != "" {
		t.Fatalf("typed into a session armed while the notice waited: %v", got)
	}
	if stopArm(name) == "" {
		t.Fatal("the arm is gone")
	}
}

// A notice that goes out never clears the arm field. An expired arm does not hold the notice
// back, and typed work would clear it; the notice leaves it as it was.
func TestNoticeLeavesTheArmFieldAlone(t *testing.T) {
	name := "notice_arm_expired"
	logPath := noticePane(t, name)
	armStop(t, name, time.Now().Add(-session.StopArmMaxAge-time.Minute))
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("inject = %v", err)
	}
	if got := typed(t, logPath); !strings.Contains(got, "a watch fired") {
		t.Fatalf("keys = %v, want the notice typed", got)
	}
	if stopArm(name) == "" {
		t.Fatal("the notice cleared the arm field")
	}
}

// A session the budget stopped keeps its hit and loses its arm. A watch that starts it again
// types its notice into a session with no arm; the notice re-arms the stop, as any new turn over
// the budget does, so that turn ends in a stop instead of running on unbudgeted.
func TestNoticeReArmsASessionOverItsBudget(t *testing.T) {
	name := "notice_over_budget"
	noticePane(t, name)
	if _, ok := UpdateSessionMeta(name, func(m *session.Meta) bool {
		m.SpendCapUSD, m.SpendCapHitAt = 5, time.Now().Add(-time.Hour).Format(time.RFC3339)
		return true
	}); !ok {
		t.Fatal("budget")
	}
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("inject = %v", err)
	}
	m, _ := session.ReadMeta(name)
	if _, armed := session.StopArmedAt(m, time.Now()); !armed || m.SpendCapArmAt != m.StopAfterTurnAt {
		t.Fatalf("arm = %q, budget arm = %q; want a live arm the budget owns", m.StopAfterTurnAt, m.SpendCapArmAt)
	}
}

// armingHandle sets the stop arm while the input is being sent, as a member pressing "stop after
// this turn" at that moment would.
type armingHandle struct {
	agents.ThreadHandle
	t    *testing.T
	name string
	got  int
}

func (h *armingHandle) Send(agents.TurnInput) error {
	h.got++
	armStop(h.t, h.name, time.Now())
	return nil
}

// armingDriver resumes to the handle, setting the arm during the resume when onResume is set.
type armingDriver struct {
	agents.Driver
	h        *armingHandle
	onResume bool
}

func (d *armingDriver) Resume(session.Meta) (agents.ThreadHandle, error) {
	if d.onResume {
		armStop(d.h.t, d.h.name, time.Now())
	}
	return d.h, nil
}

func useArmingDriver(t *testing.T, name string) *armingDriver {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	d := &armingDriver{h: &armingHandle{t: t, name: name}}
	prev, had := managedDrivers[session.KindCodex]
	managedDrivers[session.KindCodex] = d
	t.Cleanup(func() {
		if had {
			managedDrivers[session.KindCodex] = prev
			return
		}
		delete(managedDrivers, session.KindCodex)
	})
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged})
	return d
}

// The same on the Managed path: a notice leaves an arm set once its send has started, a live arm
// refuses it before the driver is reached, and the member's reply still releases the arm.
func TestManagedNoticeKeepsTheStopArm(t *testing.T) {
	name := "notice_managed_arm"
	d := useArmingDriver(t, name)
	h := d.h
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("inject = %v", err)
	}
	if h.got != 1 || stopArm(name) == "" {
		t.Fatalf("sends = %d, arm = %q; want one send and the arm kept", h.got, stopArm(name))
	}
	if err := injectSessionPrompt(name, "another notice", noticeOrigin); !errors.Is(err, errInjectStopArmed) {
		t.Fatalf("inject into the armed session = %v, want errInjectStopArmed", err)
	}
	if h.got != 1 {
		t.Fatalf("sends = %d; the armed session was sent to", h.got)
	}
	if err := injectSessionPrompt(name, "go on", agents.Origin{Kind: agents.OriginDiscord}); err != nil {
		t.Fatal(err)
	}
	// The handle arms during the member's send too; typed work releases it afterwards.
	if h.got != 2 || stopArm(name) != "" {
		t.Fatalf("sends = %d, arm = %q; want the member's reply sent and the arm released", h.got, stopArm(name))
	}
}

// An arm set while the Managed session resumes holds the notice back: nothing is sent.
func TestManagedNoticeRefusedByAnArmSetDuringTheResume(t *testing.T) {
	name := "notice_managed_resume"
	d := useArmingDriver(t, name)
	d.onResume = true
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errInjectStopArmed) {
		t.Fatalf("inject = %v, want errInjectStopArmed", err)
	}
	if d.h.got != 0 {
		t.Fatalf("sends = %d, want none", d.h.got)
	}
}

// overBudget marks name as stopped by its budget: a hit kept, no arm.
func overBudget(t *testing.T, name string) {
	t.Helper()
	if _, ok := UpdateSessionMeta(name, func(m *session.Meta) bool {
		m.SpendCapUSD, m.SpendCapHitAt = 5, time.Now().Add(-time.Hour).Format(time.RFC3339)
		m.StopAfterTurnAt, m.SpendCapArmAt, m.SpendCapArmPrev = "", "", ""
		return true
	}); !ok {
		t.Fatal("budget")
	}
}

func budgetArmed(t *testing.T, name string) {
	t.Helper()
	m, _ := session.ReadMeta(name)
	if _, armed := session.StopArmedAt(m, time.Now()); !armed || m.SpendCapArmAt != m.StopAfterTurnAt {
		t.Fatalf("arm = %q, budget arm = %q; want a live arm the budget owns", m.StopAfterTurnAt, m.SpendCapArmAt)
	}
}

// The budget re-arm on the Managed path, and after an Enter whose outcome is unknown (the text
// may have started a turn).
func TestNoticeReArmsOverBudgetOnEveryPath(t *testing.T) {
	t.Run("managed", func(t *testing.T) {
		h, m := useOriginFake(t, "notice_budget_managed")
		overBudget(t, m.Name)
		if err := injectSessionPrompt(m.Name, "a watch fired", noticeOrigin); err != nil {
			t.Fatal(err)
		}
		h.next(t)
		budgetArmed(t, m.Name)
	})
	t.Run("unknown enter", func(t *testing.T) {
		failingTmux(t, true, "server exited unexpectedly")
		name := "notice_budget_enter"
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
		overBudget(t, name)
		if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
			t.Fatalf("inject = %v, want nil (counted as sent)", err)
		}
		budgetArmed(t, name)
	})
}

// A member who arms the stop while a notice is on its way into a session over its budget keeps
// that arm as their own: the notice's budget re-arm does not take it over, so raising the budget
// afterwards does not drop it.
func TestNoticeBudgetReArmKeepsTheMembersArm(t *testing.T) {
	name := "notice_budget_member"
	d := useArmingDriver(t, name)
	overBudget(t, name)
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatal(err)
	}
	if d.h.got != 1 {
		t.Fatalf("sends = %d", d.h.got)
	}
	armed := stopArm(name)
	if m, _ := session.ReadMeta(name); armed == "" || m.SpendCapArmAt != "" {
		t.Fatalf("arm = %q, budget arm = %q; want the member's arm, not the budget's", armed, m.SpendCapArmAt)
	}
	if _, ok := setSpendCap(name, 50, session.Spend{USD: 6}); !ok {
		t.Fatal("raise")
	}
	if got := stopArm(name); got != armed {
		t.Fatalf("arm after raising the budget = %q, want the member's %q", got, armed)
	}
}

// swapTmux is a fake tmux that, once it has answered trigger, replaces itself with a file that
// cannot be executed: every later call fails in fork/exec, before tmux runs at all.
func swapTmux(t *testing.T, trigger string) string {
	t.Helper()
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	garbage := filepath.Join(t.TempDir(), "garbage")
	if err := os.WriteFile(garbage, []byte("\x00\x01\x02 not a program\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) ;;
  list-panes) printf '1 %%7\n' ;;
  capture-pane) printf '\n' ;;
  load-buffer) /bin/cat > /dev/null ;;
esac
[ "$1" = "$SWAP_ON" ] && /bin/mv "$SWAP_GARBAGE" "$0"
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("SWAP_ON", trigger)
	t.Setenv("SWAP_GARBAGE", garbage)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	isolateAgentConfigDirs(t)
	return logPath
}

// A tmux that could not even be started for the text typed nothing: retried. One that could not
// be started for the Enter leaves the text in a live box: counted as sent, since a retry would
// type a second copy after it.
func TestNoticeTmuxThatNeverStarted(t *testing.T) {
	t.Run("text", func(t *testing.T) {
		swapTmux(t, "list-panes")
		name := "notice_exec_text"
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
		if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errPromptNotTyped) {
			t.Fatalf("inject = %v, want errPromptNotTyped", err)
		}
	})
	t.Run("enter", func(t *testing.T) {
		logPath := swapTmux(t, "send-keys")
		name := "notice_exec_enter"
		session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
		if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
			t.Fatalf("inject = %v, want nil (counted as sent)", err)
		}
		if got := typed(t, logPath); got != "-l -- a watch fired" {
			t.Fatalf("keys = %v, want the text typed and the Enter never run", got)
		}
	})
}

// How a failed tmux call is sorted: nothing ran only when tmux never started or said the pane is
// gone; a timeout is unknown whatever the output says, and an Enter that never started is unknown.
func TestTmuxFailureSorting(t *testing.T) {
	t.Setenv("AF_TMUX_SOCKET", "")
	notStarted := func(body string) error {
		dir := t.TempDir()
		if body != "" {
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("PATH", dir)
		_, err := tmuxx.CombinedOutput("send-keys", "x")
		return err
	}
	forkErr := notStarted("\x00\x01\x02 not a program\n")
	missingErr := notStarted("")
	// The pipes for the output could not be made (EMFILE): Start fails before any process.
	pipeErr := fmt.Errorf("%w: %w", tmuxx.ErrNotStarted, os.NewSyscallError("pipe2", syscall.EMFILE))
	gone := []byte("can't find pane: %7")
	timeout := fmt.Errorf("tmux send-keys timed out (outcome unknown): %w", context.DeadlineExceeded)
	exit1 := &exec.ExitError{}
	for _, tc := range []struct {
		name        string
		err         error
		out         []byte
		text, enter bool // errPromptNotTyped from textErr / enterErr
	}{
		{"fork/exec failed", forkErr, nil, true, false},
		{"binary missing", missingErr, nil, true, false},
		{"pipe2 failed", pipeErr, nil, true, false},
		{"pane gone", exit1, gone, true, true},
		{"timeout with a pane-gone message", timeout, gone, false, false},
		{"plain exit 1", exit1, []byte("something else"), false, false},
	} {
		if got := errors.Is(textErr(tc.err, tc.out), errPromptNotTyped); got != tc.text {
			t.Errorf("%s: text not typed = %v, want %v (err %v)", tc.name, got, tc.text, tc.err)
		}
		if got := errors.Is(enterErr(tc.err, tc.out), errPromptNotTyped); got != tc.enter {
			t.Errorf("%s: enter not typed = %v, want %v", tc.name, got, tc.enter)
		}
	}
}

// A capture of the box that never answers ends at the one-shot deadline: the notice is refused
// untyped (an unreadable box is not an empty one) and the terminal lock is free again.
func TestNoticeBoxReadIsBounded(t *testing.T) {
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) ;;
  list-panes) printf '1 %%7\n' ;;
  capture-pane) exec /bin/sleep 5 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX_TEST_LOG", logPath)
	t.Setenv("AF_TMUX_SOCKET", "")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	isolateAgentConfigDirs(t)
	old := tmuxx.OneShotTimeout
	tmuxx.OneShotTimeout = 200 * time.Millisecond
	t.Cleanup(func() { tmuxx.OneShotTimeout = old })
	name := "notice_box_hang"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	t.Cleanup(func() { lateWatch.Delete(name) })
	armLateWatch(name, "%7", "SLOW 再レビュー")
	start := time.Now()
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); !errors.Is(err, errInjectPromptInBox) {
		t.Fatalf("inject = %v, want errInjectPromptInBox", err)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("inject took %v, want it cut at the deadline", d)
	}
	if got := typed(t, logPath); got != "" {
		t.Fatalf("keys = %v, want none", got)
	}
	unlock, ok := lockTerminal(name, 0)
	if !ok {
		t.Fatal("the terminal lock is still held")
	}
	unlock()
}

// A stopped prompt that comes back into the box while a multi-line notice's paste buffer loads
// is seen by the last look: no paste, no Enter, and the late-restore entry stays.
func TestNoticeRefusedByAPromptRestoredWhileTheBufferLoads(t *testing.T) {
	name := "notice_late_paste"
	logPath := noticePane(t, name)
	stubNoticePane(t, func() string {
		if b, _ := os.ReadFile(logPath); strings.Contains(string(b), "load-buffer") {
			return paneRestored
		}
		return paneEmpty
	})
	t.Cleanup(func() { lateWatch.Delete(name) })
	armLateWatch(name, "%7", "SLOW 再レビュー")
	if err := injectSessionPrompt(name, "a watch fired\nwith a second line", noticeOrigin); !errors.Is(err, errInjectPromptInBox) {
		t.Fatalf("inject = %v, want errInjectPromptInBox", err)
	}
	got, _ := os.ReadFile(logPath)
	if !strings.Contains(string(got), "load-buffer") {
		t.Fatalf("tmux log = %q, want the buffer loaded (the paste path)", got)
	}
	if strings.Contains(string(got), "paste-buffer") || strings.Contains(string(got), "Enter") {
		t.Fatalf("tmux log = %q, want no paste and no Enter", got)
	}
	if _, kept := lateWatch.Load(name); !kept {
		t.Fatal("the late-restore entry was consumed")
	}
}

// An arm set while the paste buffer loads (the last wait before a multi-line notice reaches the
// pane) refuses the notice: no paste, no Enter.
func TestNoticeRefusedByAnArmSetWhileTheBufferLoads(t *testing.T) {
	bin := t.TempDir()
	logPath := filepath.Join(bin, "tmux.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  has-session) ;;
  list-panes) printf '1 %%7\n' ;;
  capture-pane) printf '\n' ;;
  load-buffer) /bin/cat > /dev/null; /bin/cp "$ARMED_META" "$META_PATH" ;;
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
	isolateAgentConfigDirs(t)
	name := "notice_arm_paste"
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex}
	session.WriteMeta(m)
	armed := filepath.Join(t.TempDir(), "armed.json")
	m.StopAfterTurnAt = time.Now().Format(time.RFC3339)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(armed, b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARMED_META", armed)
	t.Setenv("META_PATH", session.MetaPath(name))
	if err := injectSessionPrompt(name, "a watch fired\nwith a second line", noticeOrigin); !errors.Is(err, errInjectStopArmed) {
		t.Fatalf("inject = %v, want errInjectStopArmed", err)
	}
	got, _ := os.ReadFile(logPath)
	if !strings.Contains(string(got), "load-buffer") {
		t.Fatalf("tmux log = %q, want the buffer loaded (the paste path)", got)
	}
	if strings.Contains(string(got), "paste-buffer") || strings.Contains(string(got), "Enter") {
		t.Fatalf("tmux log = %q, want no paste and no Enter", got)
	}
}

// An empty box after a stop lets an automatic send go out, but the late-restore entry stays: the
// stopped prompt can still come back after that look, and the member's next send settles it.
func TestNoticeKeepsTheLateWatchOnAnEmptyBox(t *testing.T) {
	name := "notice_late_empty"
	logPath := noticePane(t, name)
	stubNoticePane(t, func() string { return paneEmpty })
	t.Cleanup(func() { lateWatch.Delete(name) })
	armLateWatch(name, "%7", "SLOW 再レビュー")
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("inject = %v", err)
	}
	if got := typed(t, logPath); !strings.Contains(got, "a watch fired") {
		t.Fatalf("keys = %v, want the notice typed", got)
	}
	if _, kept := lateWatch.Load(name); !kept {
		t.Fatal("the late-restore entry was consumed by an automatic send")
	}
}

// A stop that could not read the box before its keys leaves an unproven mark instead of a
// late-restore entry. The box is read once, right before the text: a prompt restored while the
// paste buffer loads is found there and refused, with no key sent that could destroy it.
func TestNoticeRefusedByARestoreAfterAnUnprovenStop(t *testing.T) {
	name := "notice_unproven_paste"
	logPath := noticePane(t, name)
	stubNoticePane(t, func() string {
		if b, _ := os.ReadFile(logPath); strings.Contains(string(b), "load-buffer") {
			return paneRestored
		}
		return paneEmpty
	})
	armUnprovenBox(name, "%7", "") // the frame before the keys could not be read
	if err := injectSessionPrompt(name, "a watch fired\nwith a second line", noticeOrigin); !errors.Is(err, errInjectPromptInBox) {
		t.Fatalf("inject = %v, want errInjectPromptInBox", err)
	}
	got, _ := os.ReadFile(logPath)
	if !strings.Contains(string(got), "load-buffer") {
		t.Fatalf("tmux log = %q, want the buffer loaded (the paste path)", got)
	}
	if strings.Contains(string(got), "paste-buffer") || strings.Contains(string(got), "send-keys") {
		t.Fatalf("tmux log = %q, want no paste and no key", got)
	}
	if _, kept := unprovenBoxes.Load(name); !kept {
		t.Fatal("the unproven mark was lifted with the restored prompt in the box")
	}
}

// A send refused after an empty look (a dialog, an arm) typed nothing, so it leaves a stop's
// composer marks in place: a stopped prompt that comes back into the box after that look still
// refuses the next send instead of taking it as a suffix. The send that does go out lifts them.
func TestRefusedInjectKeepsTheComposerMarks(t *testing.T) {
	marks := []struct {
		name string
		arm  func(name string)
		kept func(name string) bool
	}{
		{"stranded", func(name string) { strandedPrompts.Store(name, struct{}{}) },
			func(name string) bool { _, ok := strandedPrompts.Load(name); return ok }},
		{"unproven", func(name string) { armUnprovenBox(name, "%7", "") },
			func(name string) bool { _, ok := unprovenBoxes.Load(name); return ok }},
	}
	refusals := []struct {
		name   string
		origin agents.Origin
		want   error
		set    func(t *testing.T, name string)
		clear  func(t *testing.T, name string)
	}{
		{"arm", noticeOrigin, errInjectStopArmed,
			func(t *testing.T, name string) { armStop(t, name, time.Now()) },
			func(t *testing.T, name string) {
				if _, ok := UpdateSessionMeta(name, func(m *session.Meta) bool { m.StopAfterTurnAt = ""; return true }); !ok {
					t.Fatal("disarm")
				}
			}},
		{"dialog", agents.Origin{Kind: agents.OriginDiscord}, errInjectDecisionPending,
			func(t *testing.T, name string) {
				m, _ := session.ReadMeta(name)
				status.PersistRev(session.UUID(m.Dir, name), "permission")
			},
			func(t *testing.T, name string) {
				m, _ := session.ReadMeta(name)
				status.PersistRev(session.UUID(m.Dir, name), "idle")
			}},
	}
	for _, mk := range marks {
		for _, r := range refusals {
			t.Run(mk.name+"/"+r.name, func(t *testing.T) {
				name := "inject_keep_" + mk.name + "_" + r.name
				logPath := noticePane(t, name)
				pane := paneEmpty
				refuse := true
				stubNoticePane(t, func() string {
					if refuse { // set while the box is read: the guard's state read comes after it
						r.set(t, name)
					}
					return pane
				})
				mk.arm(name)
				if err := injectSessionPrompt(name, "a watch fired", r.origin); !errors.Is(err, r.want) {
					t.Fatalf("inject = %v, want %v", err, r.want)
				}
				if !mk.kept(name) {
					t.Fatal("a refused send lifted the mark")
				}
				refuse = false
				r.clear(t, name)
				pane = paneRestored // the stopped prompt came back after the refused send's look
				if err := injectSessionPrompt(name, "a watch fired", r.origin); !errors.Is(err, errInjectPromptInBox) {
					t.Fatalf("inject after the restore = %v, want errInjectPromptInBox", err)
				}
				if got := typed(t, logPath); got != "" {
					t.Fatalf("typed after the restored prompt: %v", got)
				}
				pane = paneEmpty
				if err := injectSessionPrompt(name, "a watch fired", r.origin); err != nil {
					t.Fatalf("inject with an empty box = %v", err)
				}
				if got := typed(t, logPath); !strings.Contains(got, "a watch fired") {
					t.Fatalf("keys = %v, want the send typed", got)
				}
				if mk.kept(name) {
					t.Fatal("the send that went out left the mark")
				}
			})
		}
	}
}

// A send whose text could not be typed at all (tmux never started for it) is retried, so it
// leaves the stranded mark like a refusal does; one whose text went out lifts it, even when the
// Enter then failed.
func TestInjectLiftsTheComposerMarkOnlyOnceTheTextWentOut(t *testing.T) {
	for _, c := range []struct {
		trigger string
		want    error
		kept    bool
	}{
		{"list-panes", errPromptNotTyped, true}, // the text's send-keys fails in fork/exec
		{"send-keys", nil, false},               // the text went out; the Enter fails
	} {
		t.Run(c.trigger, func(t *testing.T) {
			swapTmux(t, c.trigger)
			name := "inject_lift_" + c.trigger
			session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
			stubNoticePane(t, func() string { return paneEmpty })
			strandedPrompts.Store(name, struct{}{})
			err := injectSessionPrompt(name, "a watch fired", noticeOrigin)
			if (c.want == nil) != (err == nil) || (c.want != nil && !errors.Is(err, c.want)) {
				t.Fatalf("inject = %v, want %v", err, c.want)
			}
			if _, kept := strandedPrompts.Load(name); kept != c.kept {
				t.Fatalf("stranded mark kept = %v, want %v", kept, c.kept)
			}
		})
	}
}

// The turn of a notice is armed after the guards and before the first key, and a send that failed
// leaves nothing armed.
func TestInjectArmedNoticeArmsRightBeforeTheKeys(t *testing.T) {
	name := "inject_armed"
	logPath := noticePane(t, name)
	pane := paneRestored
	stubNoticePane(t, func() string { return pane })
	armed := 0
	arm := func() {
		armed++
		if got := typed(t, logPath); got != "" {
			t.Errorf("armed after %v was typed", got)
		}
	}
	strandedPrompts.Store(name, struct{}{})
	if err := injectArmedNotice(name, "a mention", arm, time.Now()); !errors.Is(err, errInjectPromptInBox) || armed != 0 {
		t.Fatalf("refused inject = %v, armed %d", err, armed)
	}
	pane = paneEmpty
	if err := injectArmedNotice(name, "a mention", arm, time.Now()); err != nil || armed != 1 {
		t.Fatalf("inject = %v, armed %d", err, armed)
	}
	if got := typed(t, logPath); !strings.Contains(got, "a mention") {
		t.Fatalf("keys = %v", got)
	}
}
