package sessionx

// A Terminal send to a kind that only waits for its composer (agy): a boot or sign-in screen that
// outlasts the wait is refused rather than typed into, and a launch that ends during the wait ends
// the wait.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// newAgyPane is an agy session whose pane shows first until finishBoot, then the composer footer.
// What is typed before that lands in the file bootTyped reads.
func newAgyPane(t *testing.T, name, first string) *bootPane {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	testguard.IsolateTmux(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	dir := t.TempDir()
	p := &bootPane{t: t, name: name, tn: session.TmuxName(name), ends: "? for shortcuts",
		flag: filepath.Join(dir, "flag"), got: filepath.Join(dir, "got")}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	t.Cleanup(p.cancel)
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindAgy, Driver: session.DriverTUI})
	script := `echo "$FIRST"; while [ ! -e "$FLAG" ]; do if read -r -t 0.05 l; then echo "$l" >>"$GOT.boot"; fi; done; ` +
		`clear; echo '? for shortcuts      Gemini · high'; : >"$FLAG.booted"; read -r line; echo "$line" >"$GOT"; sleep 60`
	out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", p.tn, "-x", "200", "-y", "50",
		"-e", "FIRST="+first, "-e", "FLAG="+p.flag, "-e", "GOT="+p.got,
		"bash --norc -c "+session.ShellQuote(script))
	if err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)) })
	p.waitPane(first)
	p.pane = tmuxx.SessionPaneID(p.tn)

	prevPause, prevBlocker, prevCapture := bootPause, sendBlocker, captureBootPane
	prevSend, prevPoll, prevLook := bootWaitBudget, bootPollEvery, finalLookTimeout
	t.Cleanup(func() {
		bootPause, sendBlocker, captureBootPane = prevPause, prevBlocker, prevCapture
		bootWaitBudget, bootPollEvery, finalLookTimeout = prevSend, prevPoll, prevLook
	})
	bootPollEvery = 10 * time.Millisecond
	sendBlocker = func(string) string { return "" }
	bootPause = func(ctx context.Context, d time.Duration) bool {
		p.looks++
		if p.looks == 1 && p.onFirstPause != nil {
			p.onFirstPause()
		}
		return prevPause(ctx, d)
	}
	return p
}

// bootTyped is what the pane's boot phase received.
func (p *bootPane) bootTyped() string {
	b, _ := os.ReadFile(p.got + ".boot")
	return strings.TrimSpace(string(b))
}

func TestAgySendRefusesASignInThatOutlastsTheWait(t *testing.T) {
	p := newAgyPane(t, "agysignin", "Signing in...")
	bootWaitBudget = 50 * time.Millisecond
	w := p.send()
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session_starting") {
		t.Errorf("/input = %d %s, want 409 session_starting", w.Code, w.Body.String())
	}
	if got := p.bootTyped(); got != "" {
		t.Errorf("the sign-in screen was typed into: %q", got)
	}
}

// An unreadable composer alone is no proof of a boot: a dialog hides it too, and the send goes on.
func TestAgySendIsTypedWhenTheComposerIsMerelyUnreadable(t *testing.T) {
	p := newAgyPane(t, "agydialog", "Allow this tool call? (y/n)")
	bootWaitBudget = 50 * time.Millisecond
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.bootTyped(); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q, want the prompt", got)
	}
}

func TestAgySendWaitsOutTheSignIn(t *testing.T) {
	p := newAgyPane(t, "agywait", "Signing in...")
	p.onFirstPause = p.finishBoot
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.bootTyped(); got != "" {
		t.Errorf("typed into the boot: %q", got)
	}
	if got := p.read(); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q after its boot, want the prompt", got)
	}
}

// A launch that ends during the wait ends it, instead of holding the send (and the session's
// lifecycle lease) to the cap.
func TestSendDoesNotWaitOutALaunchThatEnded(t *testing.T) {
	p := newAgyPane(t, "agyended", "Signing in...")
	bootWaitBudget = time.Minute
	p.onFirstPause = func() {
		if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
			t.Error(err)
		}
	}
	start := time.Now()
	w := p.send()
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the send waited %s on a launch that had ended", took)
	}
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not_running") {
		t.Errorf("/input = %d %s, want 409 not_running", w.Code, w.Body.String())
	}
}

// The same for a launch replaced during the wait, with the old pane id or a new one: the new
// launch gets nothing and the wait ends.
func TestSendDoesNotWaitOutARelaunch(t *testing.T) {
	for name, keepServer := range relaunches {
		t.Run(name, func(t *testing.T) {
			p := newAgyPane(t, "agyrelaunch", "Signing in...")
			bootWaitBudget = time.Minute
			var untyped func()
			p.onFirstPause = func() { untyped = p.relaunch(keepServer) }
			start := time.Now()
			w := p.send()
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("the send waited %s on a launch that had ended", took)
			}
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session_starting") {
				t.Errorf("/input = %d %s, want 409 session_starting", w.Code, w.Body.String())
			}
			untyped()
		})
	}
}

func TestInjectionDoesNotWaitOutALaunchThatEnded(t *testing.T) {
	p := newAgyPane(t, "agyinjended", "Signing in...")
	bootWaitBudget = time.Minute
	p.onFirstPause = func() {
		if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
			t.Error(err)
		}
	}
	start := time.Now()
	err := injectSessionPrompt(p.name, "reply OK", replyOrigin)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the injection waited %s on a launch that had ended", took)
	}
	if !errors.Is(err, errInjectNotRunning) {
		t.Errorf("injectSessionPrompt = %v, want errInjectNotRunning", err)
	}
}
