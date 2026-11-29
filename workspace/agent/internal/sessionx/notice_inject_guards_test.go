package sessionx

// An Agent notice goes through injectSessionPrompt, and the guards /input applies to the same
// pane are applied there, once for every notice caller (watch, background-wake, stalled-tree,
// shared-copy): the composer guards, the ambiguous Enter, and the stop-after-turn arm.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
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

func stubNoticePane(t *testing.T, pane func() string) {
	t.Helper()
	old := reclaimCapture
	reclaimCapture = func(string) string { return pane() }
	t.Cleanup(func() { reclaimCapture = old })
	t.Cleanup(clearStrandedPrompts)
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
	if got := sendKeysLines(t, logPath); len(got) != 0 {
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
	if got := sendKeysLines(t, logPath); len(got) != 0 {
		t.Fatalf("typed after the stranded prompt: %v", got)
	}
	if got := classifyNoticeErr(errInjectPromptInBox, session.Meta{Kind: session.KindClaude}, session.MetaOK); got != noticeRetry {
		t.Fatalf("shared-copy outcome = %v, want retry", got)
	}
	pane = paneEmpty
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("inject with an empty box = %v", err)
	}
	if got := strings.Join(sendKeysLines(t, logPath), ","); !strings.Contains(got, "a watch fired") {
		t.Fatalf("keys = %v, want the notice typed", got)
	}
}

// failingEnterTmux is a fake tmux whose Enter fails after the text went out.
func failingEnterTmux(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	script := `#!/bin/sh
case "$1" in
  has-session) exit 0 ;;
  list-panes) printf '1 %%7\n' ;;
  capture-pane) printf '\n' ;;
  load-buffer) /bin/cat > /dev/null ;;
  send-keys) for a; do last="$a"; done; [ "$last" = Enter ] && { echo "server exited" >&2; exit 1; } ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	isolateAgentConfigDirs(t)
}

// An Enter that fails after the text went out may have landed. A notice counts it as sent, so
// no caller retries it into a second copy; the chat bridge still hears errInjectTyped.
func TestNoticeCountsAFailedEnterAsSent(t *testing.T) {
	failingEnterTmux(t)
	name := "notice_enter_failed"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("notice inject = %v, want nil (counted as sent)", err)
	}
	if err := injectSessionPrompt(name, "go on", agents.Origin{Kind: agents.OriginDiscord}); !errors.Is(err, errInjectTyped) {
		t.Fatalf("bridge inject = %v, want errInjectTyped", err)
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
	if got := sendKeysLines(t, logPath); len(got) != 0 {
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

// An arm set after the notice's look, while the notice is still on its way, is not released by
// it (Terminal: set while the composer guards run).
func TestNoticeKeepsAnArmSetDuringTheSend(t *testing.T) {
	name := "notice_arm_race"
	logPath := noticePane(t, name)
	stubNoticePane(t, func() string {
		armStop(t, name, time.Now())
		return paneEmpty
	})
	strandedPrompts.Store(name, struct{}{}) // makes the guard read the pane, after the arm check
	if err := injectSessionPrompt(name, "a watch fired", noticeOrigin); err != nil {
		t.Fatalf("inject = %v", err)
	}
	if got := strings.Join(sendKeysLines(t, logPath), ","); !strings.Contains(got, "a watch fired") {
		t.Fatalf("keys = %v, want the notice typed", got)
	}
	if stopArm(name) == "" {
		t.Fatal("the notice released an arm set during its send")
	}
}

// armOnSendHandle sets the stop arm while the input is being sent, as a member pressing "stop
// after this turn" at that moment would.
type armOnSendHandle struct {
	agents.ThreadHandle
	t    *testing.T
	name string
	got  int
}

func (h *armOnSendHandle) Send(agents.TurnInput) error {
	h.got++
	armStop(h.t, h.name, time.Now())
	return nil
}

type armOnSendDriver struct {
	agents.Driver
	h *armOnSendHandle
}

func (d *armOnSendDriver) Resume(session.Meta) (agents.ThreadHandle, error) { return d.h, nil }

// The same on the Managed path: a notice leaves an arm set during its send, and a live arm
// refuses it before the driver is reached.
func TestManagedNoticeKeepsTheStopArm(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", filepath.Join(t.TempDir(), "sessions"))
	name := "notice_managed_arm"
	h := &armOnSendHandle{t: t, name: name}
	prev, had := managedDrivers[session.KindCodex]
	managedDrivers[session.KindCodex] = &armOnSendDriver{h: h}
	t.Cleanup(func() {
		if had {
			managedDrivers[session.KindCodex] = prev
			return
		}
		delete(managedDrivers, session.KindCodex)
	})
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCodex, Driver: session.DriverManaged})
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
