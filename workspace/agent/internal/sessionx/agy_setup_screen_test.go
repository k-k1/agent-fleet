package sessionx

// An agy session on its first-run screens (color scheme, terms): it does not read as waiting for
// input, every sender is refused before anything is typed (Enter there can turn the
// data-collection box on), and the mirror is told which screen it is.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// agyTermsFrame is the terms screen of agy 1.6.4, shortened.
const agyTermsFrame = "Terms of Service & Data Use\n\n  > [ ] Yes, I agree to help improve Antigravity CLI\n\n" +
	"    [Previous]      [Done]\n\n  ↑/↓ Navigate · enter Toggle"

// newAgySetupPane is an agy pane on the terms screen until finishBoot, read by the real blocker.
func newAgySetupPane(t *testing.T, name string) *bootPane {
	t.Helper()
	p := newAgyPane(t, name, agyTermsFrame)
	sendBlocker = promptBlocker
	bootWaitBudget = 50 * time.Millisecond
	return p
}

func TestAgySetupScreenRefusesASend(t *testing.T) {
	p := newAgySetupPane(t, "agyterms")
	w := p.send()
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "agy_setup_pending") {
		t.Errorf("/input = %d %s, want 409 agy_setup_pending", w.Code, w.Body.String())
	}
	if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errInjectDecisionPending) {
		t.Errorf("injectSessionPrompt = %v, want errInjectDecisionPending", err)
	}
	p.noneTypedInBoot()
	// A peer message is refused back to its sender, not held for later.
	if queueableBlocker(agy.SetupScreenState) {
		t.Error("a peer message would be queued on the setup screen")
	}
}

// Answering the screen is key input, which the refusal must leave open.
func TestAgySetupScreenTakesKeys(t *testing.T) {
	p := newAgySetupPane(t, "agytermskeys")
	req := httptest.NewRequest("POST", "/sessions/"+p.name+"/input", strings.NewReader(`{"keys":["Down"]}`))
	req.SetPathValue("name", p.name)
	w := httptest.NewRecorder()
	HandleSessionInput(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("keys = %d %s, want 200", w.Code, w.Body.String())
	}
}

// The launch prompt has its own path, which asks no blocker.
func TestAgySetupScreenFailsTheLaunchPrompt(t *testing.T) {
	p := newAgySetupPane(t, "agytermsinit")
	initialReadyBudget = 50 * time.Millisecond
	if got := typeInitialPromptKeys(p.name, "reply OK", 0, nil); got != session.InitialPromptFailed {
		t.Errorf("launch prompt = %q, want %q", got, session.InitialPromptFailed)
	}
	p.noneTypedInBoot()
}

func TestAgySetupScreenIsNotWaitingForInput(t *testing.T) {
	p := newAgySetupPane(t, "agytermsstate")
	m, ok := session.ReadMeta(p.name)
	if !ok {
		t.Fatal("no meta")
	}
	terminal := transcriptTraitsOf(m.Kind).terminalState
	if terminal == nil {
		t.Fatal("the mirror is told nothing about agy's screen")
	}
	if got := DriveState(m, true, false); got != "permission" {
		t.Errorf("DriveState = %q, want permission", got)
	}
	if got := terminal(p.name); got != agy.SetupScreenState {
		t.Errorf("terminalState = %q, want %q", got, agy.SetupScreenState)
	}
	// Control: once answered, the same session takes input again.
	p.finishBoot()
	if got := DriveState(m, true, false); got == "permission" {
		t.Errorf("DriveState after the screen = %q", got)
	}
	if got := terminal(p.name); got != "" {
		t.Errorf("terminalState after the screen = %q", got)
	}
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input after the screen = %d %s", w.Code, w.Body.String())
	}
	if got := p.read(); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q, want the prompt", got)
	}
}
