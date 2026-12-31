package sessionx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// gatePaneFake is a copilot session whose real pane records the first line it is sent, while the
// screens the Agent reads are captured copilot frames: before until the Enter, then after.
type gatePaneFake struct {
	t             *testing.T
	name, got     string
	pane          string
	before, after string
}

func copilotFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../agents/copilot/testdata/signin/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newGatePane(t *testing.T, name, before, after string) *gatePaneFake {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	testguard.IsolateTmux(t)
	withTempHome(t)
	t.Setenv("COPILOT_HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	p := &gatePaneFake{t: t, name: name, got: filepath.Join(t.TempDir(), "got"),
		before: copilotFrame(t, before), after: copilotFrame(t, after)}
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCopilot, Driver: session.DriverTUI,
		InitialPromptState: session.InitialPromptPending})
	tn := session.TmuxName(name)
	out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", tn, "-x", "200", "-y", "50", "-e", "GOT="+p.got,
		// The sleep is longer than submitSettle below: a shell that records the line late, as on a
		// busy host, on every run.
		"bash --norc -c "+session.ShellQuote(`echo up; read -r line; sleep 0.2; echo "$line" >"$GOT"; sleep 60`)+" # "+session.ExitRecorder(name))
	if err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Run("kill-session", "-t", session.ExactTarget(tn)) })
	for deadline := time.Now().Add(time.Minute); !strings.Contains(tmuxx.CapturePane(tn), "up"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the pane never started")
		}
	}
	p.pane = tmuxx.SessionPaneID(tn)

	restoreSubmitSeams(t)
	// A read that follows the Enter waits for the pane to record the line. Without the wait the
	// short submitSettle races the shell: the watch reads before's empty composer and calls the
	// prompt taken.
	var entering atomic.Bool
	submitPause = func(d time.Duration) {
		time.Sleep(d)
		entering.Store(true)
	}
	captureBootPane = func(context.Context, string) (string, error) {
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
			if b, _ := os.ReadFile(p.got); len(b) > 0 {
				return p.after, nil
			}
			if !entering.Load() || time.Now().After(deadline) {
				return p.before, nil
			}
		}
	}
	submitCheckWindow, submitCheckEvery = 2*time.Second, 10*time.Millisecond
	submitSettle = 50 * time.Millisecond
	return p
}

// restoreSubmitSeams puts back the capture and the submit watch's timings after the test.
func restoreSubmitSeams(t *testing.T) {
	capture, window, every := captureBootPane, submitCheckWindow, submitCheckEvery
	settle, enter, pause, budget := submitSettle, heldEnterEvery, initialHeldPause, initialHeldBudget
	observe, key, erase, round, press := enterObserve, keyTimeout, eraseBudget, eraseEvery, pressKeys
	short, launch, submit := lockedRead, paneLaunch, submitPause
	t.Cleanup(func() {
		enterObserve, keyTimeout, eraseBudget, eraseEvery = observe, key, erase, round
		pressKeys = press
		lockedRead, paneLaunch, submitPause = short, launch, submit
		captureBootPane, submitCheckWindow, submitCheckEvery = capture, window, every
		submitSettle, heldEnterEvery, initialHeldPause, initialHeldBudget = settle, enter, pause, budget
	})
}

func (p *gatePaneFake) input(prompt string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/sessions/"+p.name+"/input", strings.NewReader(`{"prompt":"`+prompt+`"}`))
	req.SetPathValue("name", p.name)
	w := httptest.NewRecorder()
	HandleSessionInput(w, req)
	return w
}

// read is the first line the pane read; a sentinel sent now is that line when nothing was typed.
func (p *gatePaneFake) read() string {
	p.t.Helper()
	if b, _ := os.ReadFile(p.got); len(b) == 0 {
		if err := tmuxx.Run("send-keys", "-t", p.pane, "SENTINEL", "Enter"); err != nil {
			p.t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(p.got)
		if strings.HasSuffix(string(b), "\n") {
			return strings.TrimSpace(string(b))
		}
		if time.Now().After(deadline) {
			p.t.Fatal("the pane read no line")
		}
	}
}

func (p *gatePaneFake) want(w *httptest.ResponseRecorder, status int, typed string) {
	p.t.Helper()
	if w.Code != status {
		p.t.Errorf("/input = %d %s, want %d", w.Code, w.Body.String(), status)
	}
	if status != http.StatusOK && !strings.Contains(w.Body.String(), "copilot_sign_in") {
		p.t.Errorf("/input = %s, want code copilot_sign_in", w.Body.String())
	}
	if got := p.read(); got != typed {
		p.t.Errorf("the pane read %q, want %q", got, typed)
	}
}

func TestSubmitGateOnInput(t *testing.T) {
	cases := []struct {
		name, before, after, prompt string
		status                      int
		typed                       string
	}{
		{"signed out", "signed-out", "signed-out", "reply OK", http.StatusConflict, "SENTINEL"},
		{"rejected token", "rejected-token", "rejected-token", "reply OK", http.StatusConflict, "SENTINEL"},
		{"signed out takes /login", "signed-out", "signed-out", "/login", http.StatusOK, "/login"},
		{"stuck prompt", "load-failed", "load-failed", "reply OK", http.StatusConflict, "SENTINEL"},
		{"stuck prompt takes no command", "load-failed", "load-failed", "/login", http.StatusConflict, "SENTINEL"},
		{"doubtful submit that stays", "list-failed", "load-failed", "reply OK", http.StatusConflict, "reply OK"},
		{"doubtful submit that leaves", "list-failed", "list-failed", "reply OK", http.StatusOK, "reply OK"},
		{"healthy", "healthy-wide", "load-failed", "reply OK", http.StatusOK, "reply OK"},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := newGatePane(t, "gate"+string(rune('a'+i)), c.before, c.after)
			p.want(p.input(c.prompt), c.status, c.typed)
		})
	}
}

// The composer reads as up while a turn runs, narrow pane included, so no send waits; a permission
// prompt that opens after the first read must still stop the text and its Enter.
func TestSubmitGatePermissionOpensBeforeTheKeys(t *testing.T) {
	p := newGatePane(t, "gate-late-permission", "healthy-wide", "healthy-wide")
	b, err := os.ReadFile("../agents/copilot/testdata/footer/working-26.txt")
	if err != nil {
		t.Fatal(err)
	}
	p.before = string(b)
	prev := sendBlocker
	t.Cleanup(func() { sendBlocker = prev })
	// The first read is promptBlocker itself and finds nothing; sendBlocker is the one at the keys.
	sendBlocker = func(string) string { return "permission" }
	w := p.input("late words")
	if w.Code != http.StatusConflict {
		t.Errorf("/input = %d %s, want 409", w.Code, w.Body.String())
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("typed %q into a pane with a permission prompt", got)
	}
}

// Text still in the composer with no failure on screen is not called lost.
func TestSubmitGateKeepsQuietAboutHeldText(t *testing.T) {
	p := newGatePane(t, "gateheld", "list-failed", "list-failed")
	p.after = strings.Replace(p.after, "\n❯", "\n❯ reply OK", 1)
	submitCheckWindow = 100 * time.Millisecond
	p.want(p.input("reply OK"), http.StatusOK, "reply OK")
}

// A submit that leaves the composer is answered at once, not after the window.
func TestSubmitGateStopsWhenTheComposerEmpties(t *testing.T) {
	p := newGatePane(t, "gatequick", "list-failed", "list-failed")
	submitCheckWindow = time.Hour
	p.want(p.input("reply OK"), http.StatusOK, "reply OK")
}

// Server-side injections (chat replies, notices) get the same refusal, before and after the keys.
func TestSubmitGateOnInjection(t *testing.T) {
	for _, c := range []struct {
		name, before, after, typed string
		origin                     agents.Origin
	}{
		{name: "injsignedout", before: "signed-out", after: "signed-out", typed: "SENTINEL"},
		{name: "injstays", before: "list-failed", after: "load-failed", typed: "reply OK"},
		// A notice whose typing fails after the text went out counts as sent; a refused one must not.
		{name: "notesignedout", before: "signed-out", after: "signed-out", typed: "SENTINEL",
			origin: agents.Origin{Kind: agents.OriginNotice}},
		{name: "notestays", before: "list-failed", after: "load-failed", typed: "reply OK",
			origin: agents.Origin{Kind: agents.OriginNotice}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newGatePane(t, c.name, c.before, c.after)
			err := injectSessionPrompt(p.name, "reply OK", c.origin)
			if !isGateRefusal(err) {
				t.Fatalf("inject = %v, want the sign-in refusal", err)
			}
			if !errors.Is(err, errPromptNotTyped) || errors.Is(err, errInjectTyped) {
				t.Errorf("inject = %v, want it reported as not submitted", err)
			}
			if !strings.Contains(injectFailureReason(err), "not signed in") &&
				!strings.Contains(injectFailureReason(err), "サインイン") {
				t.Errorf("chat reason = %q", injectFailureReason(err))
			}
			if got := p.read(); got != c.typed {
				t.Errorf("the pane read %q, want %q", got, c.typed)
			}
		})
	}
}

func TestSubmitGateOnInitialPrompt(t *testing.T) {
	for _, c := range []struct{ name, before, after, typed string }{
		{"gateinitial", "signed-out", "signed-out", "SENTINEL"},
		{"gateinitstays", "list-failed", "load-failed", "reply OK"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newGatePane(t, c.name, c.before, c.after)
			deliverInitialPrompt(p.name, "reply OK", raiseInitialPrompt(p.name))
			m, ok := session.ReadMeta(p.name)
			if !ok || m.InitialPromptState != session.InitialPromptFailed || m.InitialPromptReason != "copilot_sign_in" {
				t.Errorf("initial prompt = %q / %q, want failed / copilot_sign_in", m.InitialPromptState, m.InitialPromptReason)
			}
			if got := p.read(); got != c.typed {
				t.Errorf("the pane read %q, want %q", got, c.typed)
			}
		})
	}
}

// A slash command starts no turn: on a doubtful screen it is typed and not watched.
func TestSubmitGateDoesNotWatchSlashCommands(t *testing.T) {
	p := newGatePane(t, "gateslash", "list-failed", "load-failed")
	p.want(p.input("/login"), http.StatusOK, "/login")
}

// The Console adds its model-load line to a prompt_left_in_box error by finding this phrase in the
// message (console/src/core/api/client.ts, MODEL_LOAD_FAILED_RE): the code stays the one every
// sender treats as possibly typed, and the reason rides in the message.
func TestSubmitLeftModelFailedKeepsTheCodeAndTheConsolePhrase(t *testing.T) {
	if errSubmitLeftModelFailed.code != "prompt_left_in_box" {
		t.Errorf("code = %q, want prompt_left_in_box", errSubmitLeftModelFailed.code)
	}
	if !strings.Contains(errSubmitLeftModelFailed.msg, "cannot load its models") {
		t.Errorf("message %q lacks the phrase the Console looks for", errSubmitLeftModelFailed.msg)
	}
	if strings.Contains(errSubmitLeft.msg, "cannot load its models") {
		t.Errorf("the plain refusal names a model-load failure: %q", errSubmitLeft.msg)
	}
}
