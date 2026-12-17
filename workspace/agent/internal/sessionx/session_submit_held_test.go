package sessionx

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The keys a copilot send presses, as a raw terminal reads them.
const (
	keyEnter = "\r"
	keyErase = "\x15" // C-u
)

// heldPane is a copilot session whose real pane records every key, while the screen the Agent
// reads is the captured frame screen picks for the keys so far.
type heldPane struct {
	gatePaneFake
}

func startupFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../agents/copilot/testdata/startup/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func newHeldPane(t *testing.T, name string, screen func(keys string) string) *heldPane {
	t.Helper()
	p := &heldPane{*newGatePane(t, name, "healthy-wide", "healthy-wide")}
	_ = tmuxx.Run("kill-session", "-t", session.ExactTarget(session.TmuxName(name)))
	testguard.IsolateTmux(t)
	tn := session.TmuxName(name)
	out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", tn, "-x", "200", "-y", "50", "-e", "GOT="+p.got,
		"bash --norc -c "+session.ShellQuote(`stty raw -echo; echo up; exec cat >"$GOT"`)+" # "+session.ExitRecorder(name))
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
	captureBootPane = paneScreen(p, screen)
	submitCheckWindow, submitCheckEvery = 2*time.Second, 20*time.Millisecond
	submitSettle, heldEnterEvery = 300*time.Millisecond, 100*time.Millisecond
	return p
}

// paneScreen is captureBootPane answering screen for the keys the pane has read so far.
func paneScreen(p *heldPane, screen func(keys string) string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) {
		b, _ := os.ReadFile(p.got)
		return screen(string(b)), nil
	}
}

// keys is what the pane has read, once the pane has had time to read what was sent.
func (p *heldPane) keys() string {
	p.t.Helper()
	if err := tmuxx.Run("send-keys", "-t", p.pane, "-l", "END"); err != nil {
		p.t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(p.got)
		if before, ok := strings.CutSuffix(string(b), "END"); ok {
			return before
		}
		if time.Now().After(deadline) {
			p.t.Fatal("the pane read nothing")
		}
	}
}

// heldUntil is copilot refusing the submit until the Enter numbered taken: an empty composer
// before the first key, the held frame after it, and the running turn once it takes it. An erase
// empties the composer.
func heldUntil(t *testing.T, taken int) func(string) string {
	before, held := startupFrame(t, "erased-after-refusal"), startupFrame(t, "held")
	running := startupFrame(t, "taken-after-refusal")
	return func(keys string) string {
		// Enters since the last erase: each further attempt is typed into an empty composer.
		since := keys[strings.LastIndex(keys, keyErase)+1:]
		switch enters := strings.Count(keys, keyEnter); {
		case taken > 0 && enters >= taken:
			return running
		case !strings.Contains(since, keyEnter):
			return before
		default:
			return held
		}
	}
}

func TestHeldSubmitIsEnteredAgain(t *testing.T) {
	p := newHeldPane(t, "held-again", heldUntil(t, 3))
	submitCheckWindow = time.Minute
	w := p.input("reply OK")
	if w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s, want 200", w.Code, w.Body.String())
	}
	if got, want := p.keys(), "reply OK"+strings.Repeat(keyEnter, 3); got != want {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

func TestHeldSubmitIsErasedAndRefused(t *testing.T) {
	p := newHeldPane(t, "held-refused", heldUntil(t, 0))
	submitCheckWindow = 400 * time.Millisecond
	w := p.input("reply OK")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session_starting") {
		t.Errorf("/input = %d %s, want 409 session_starting", w.Code, w.Body.String())
	}
	got := p.keys()
	if !strings.HasSuffix(got, keyErase+"\x7f") {
		t.Errorf("keys = %q, want the held text erased", got)
	}
}

// Text that was in the composer before this send is not this send's to erase.
func TestHeldSubmitKeepsADraftThatWasThere(t *testing.T) {
	held := startupFrame(t, "held")
	p := newHeldPane(t, "held-draft", func(string) string { return held })
	submitCheckWindow = 200 * time.Millisecond
	err := typeLineAndSubmit(p.name, p.pane, "reply OK")
	if !isGateRefusal(err) || errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want a refusal that leaves the text typed", err)
	}
	if got := p.keys(); strings.Contains(got, keyErase) {
		t.Errorf("keys = %q: erased a draft this send did not type", got)
	}
}

// The composer can read empty right after the Enter, before copilot has drawn the text.
func TestHeldSubmitIsNotTakenByAnEarlyEmptyComposer(t *testing.T) {
	screen := heldUntil(t, 2)
	empty := startupFrame(t, "erased-after-refusal")
	var entered time.Time
	p := newHeldPane(t, "held-late", func(keys string) string {
		if strings.Count(keys, keyEnter) == 1 {
			if entered.IsZero() {
				entered = time.Now()
			}
			if time.Since(entered) < 100*time.Millisecond {
				return empty
			}
		}
		return screen(keys)
	})
	if w := p.input("reply OK"); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s, want 200", w.Code, w.Body.String())
	}
	if got := strings.Count(p.keys(), keyEnter); got != 2 {
		t.Errorf("%d Enters, want 2", got)
	}
}

// A turn on screen is proof enough: nothing is waited for.
func TestHeldSubmitStopsAtARunningTurn(t *testing.T) {
	p := newHeldPane(t, "held-running", heldUntil(t, 1))
	submitCheckWindow, submitSettle = time.Hour, time.Hour
	if w := p.input("reply OK"); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s, want 200", w.Code, w.Body.String())
	}
}

// A stop that arrives while the prompt is held takes the prompt with it.
func TestHeldSubmitIsNotEnteredAfterAStop(t *testing.T) {
	screen := heldUntil(t, 2)
	p := newHeldPane(t, "held-stopped", nil)
	captureBootPane = paneScreen(p, func(keys string) string {
		if strings.Count(keys, keyEnter) == 1 && !strings.Contains(keys, keyErase) {
			noteStop(p.name)
		}
		return screen(keys)
	})
	submitCheckWindow = time.Minute
	err := typeLineAndSubmit(p.name, p.pane, "reply OK")
	var refused *sendRefused
	if !errors.As(err, &refused) || refused.code != "send_stopped" || !errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want send_stopped with nothing typed", err)
	}
	if got := strings.Count(p.keys(), keyEnter); got != 1 {
		t.Errorf("%d Enters, want the one before the stop", got)
	}
}

func TestHeldNoticeIsReportedAsNotSubmitted(t *testing.T) {
	p := newHeldPane(t, "held-notice", heldUntil(t, 0))
	submitCheckWindow = 200 * time.Millisecond
	err := injectSessionPrompt(p.name, "reply OK", agents.Origin{Kind: agents.OriginNotice})
	if !errors.Is(err, errPromptNotTyped) || errors.Is(err, errInjectTyped) || !isGateRefusal(err) {
		t.Errorf("inject = %v, want a refusal with nothing submitted", err)
	}
}

func initialState(t *testing.T, name string) (string, string) {
	t.Helper()
	m, ok := session.ReadMeta(name)
	if !ok {
		t.Fatal("no meta")
	}
	return m.InitialPromptState, m.InitialPromptReason
}

// Nobody is there to send a launch prompt again: it is typed again until copilot takes it.
func TestHeldInitialPromptIsTypedAgain(t *testing.T) {
	p := newHeldPane(t, "held-initial", nil)
	// Held through the whole first attempt, taken on the second attempt's Enter.
	held := heldUntil(t, 0)
	running := startupFrame(t, "taken-after-refusal")
	captureBootPane = paneScreen(p, func(keys string) string {
		if i := strings.LastIndex(keys, keyErase); i >= 0 && strings.Contains(keys[i:], keyEnter) {
			return running
		}
		return held(keys)
	})
	submitCheckWindow, initialHeldPause, initialHeldBudget = 200*time.Millisecond, 10*time.Millisecond, time.Minute
	deliverInitialPrompt(p.name, "reply OK")
	if state, reason := initialState(t, p.name); state == session.InitialPromptFailed {
		t.Errorf("initial prompt = %q / %q, want it delivered", state, reason)
	}
	if got := strings.Count(p.keys(), "reply OK"); got != 2 {
		t.Errorf("typed %d times, want 2", got)
	}
}

func TestHeldInitialPromptGivesUpWithAReason(t *testing.T) {
	p := newHeldPane(t, "held-initial-out", heldUntil(t, 0))
	submitCheckWindow, initialHeldPause, initialHeldBudget = 100*time.Millisecond, 10*time.Millisecond, 300*time.Millisecond
	deliverInitialPrompt(p.name, "reply OK")
	if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "session_starting" {
		t.Errorf("initial prompt = %q / %q, want failed / session_starting", state, reason)
	}
}

func TestHeldInitialPromptIsDroppedByAStop(t *testing.T) {
	p := newHeldPane(t, "held-initial-stop", heldUntil(t, 0))
	submitCheckWindow, initialHeldPause, initialHeldBudget = 100*time.Millisecond, 10*time.Millisecond, time.Minute
	prev := bootPause
	t.Cleanup(func() { bootPause = prev })
	bootPause = func(ctx context.Context, d time.Duration) bool {
		if d == initialHeldPause {
			noteStop(p.name)
		}
		return prev(ctx, d)
	}
	deliverInitialPrompt(p.name, "reply OK")
	if state, _ := initialState(t, p.name); state != session.InitialPromptFailed {
		t.Errorf("initial prompt = %q, want failed", state)
	}
	if got := strings.Count(p.keys(), "reply OK"); got != 1 {
		t.Errorf("typed %d times, want 1", got)
	}
}
