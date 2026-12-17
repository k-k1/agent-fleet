package sessionx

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

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/kiro"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// newInstallPane is a kiro session whose pane runs its installer: it discards what is typed until
// finishBoot, which draws the composer, and release ends the install the pane is marked with.
func newInstallPane(t *testing.T, name string) (p *bootPane, release func()) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	testguard.IsolateTmux(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	dir := t.TempDir()
	p = &bootPane{t: t, name: name, tn: session.TmuxName(name), ends: "ask a question",
		flag: filepath.Join(dir, "flag"), got: filepath.Join(dir, "got")}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	t.Cleanup(p.cancel)
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindKiro, Driver: session.DriverTUI})
	script := `echo '[install-kiro] downloading'; while [ ! -e "$FLAG" ]; do read -r -t 0.05 lost; done; ` +
		`clear; echo 'ask a question or describe a task'; : >"$FLAG.booted"; read -r line; echo "$line" >"$GOT"; sleep 60`
	out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", p.tn, "-x", "200", "-y", "50",
		"-e", "FLAG="+p.flag, "-e", "GOT="+p.got, "bash --norc -c "+session.ShellQuote(script))
	if err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)) })
	p.waitPane("[install-kiro]")
	p.pane = tmuxx.SessionPaneID(p.tn)
	release = kiro.HoldPaneInstall(p.pane)
	t.Cleanup(func() { release() })

	prevPause := bootPause
	prevSend, prevInitial, prevInstall, prevPoll := bootWaitBudget, initialReadyBudget, initialInstallBudget, bootPollEvery
	t.Cleanup(func() {
		bootPause = prevPause
		bootWaitBudget, initialReadyBudget, initialInstallBudget, bootPollEvery = prevSend, prevInitial, prevInstall, prevPoll
	})
	bootPollEvery = 10 * time.Millisecond
	bootPause = func(ctx context.Context, d time.Duration) bool {
		p.looks++
		if p.onFirstPause != nil && p.looks == 1 {
			p.onFirstPause()
		}
		return prevPause(ctx, d)
	}
	return p, release
}

func TestKiroSendIsRefusedWhileTheLaunchInstalls(t *testing.T) {
	p, _ := newInstallPane(t, "kiroinstall")
	bootWaitBudget = 50 * time.Millisecond
	p.refused(p.send(), http.StatusConflict, "session_starting")
}

func TestKiroSendWaitsOutAShortInstall(t *testing.T) {
	p, release := newInstallPane(t, "kiroshort")
	p.onFirstPause = func() {
		release()
		p.finishBoot()
	}
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.read(); got != "reply OK" {
		t.Errorf("the pane read %q", got)
	}
}

// The ready budget starts again when the install ends: the TUI has yet to boot then.
func TestKiroInitialPromptWaitsForTheInstall(t *testing.T) {
	p, release := newInstallPane(t, "kiroinit")
	initialReadyBudget = 500 * time.Millisecond
	start, released, pause := time.Now(), false, bootPause
	bootPause = func(ctx context.Context, d time.Duration) bool {
		switch {
		case !released && time.Since(start) > 2*initialReadyBudget:
			released = true
			release()
		case released:
			p.finishBoot()
		}
		return pause(ctx, d)
	}
	if got := typeInitialPrompt(p.name, "reply OK"); got == session.InitialPromptFailed {
		t.Fatalf("typeInitialPrompt = %q", got)
	}
	if got := p.read(); got != "reply OK" {
		t.Errorf("the pane read %q", got)
	}
}

func TestKiroInitialPromptFailsOnAnInstallThatOutlastsItsBudget(t *testing.T) {
	p, _ := newInstallPane(t, "kirolong")
	initialInstallBudget = 50 * time.Millisecond
	if got := typeInitialPrompt(p.name, "reply OK"); got != session.InitialPromptFailed {
		t.Errorf("typeInitialPrompt = %q, want failed", got)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}

// The stop's Escape does not end the install, so the prompt must be given up while it still runs.
func TestKiroInitialPromptIsDroppedByAStopDuringTheInstall(t *testing.T) {
	p, _ := newInstallPane(t, "kirostop")
	initialInstallBudget = time.Minute
	p.onFirstPause = func() { noteStop(p.name) }
	start := time.Now()
	if got := typeInitialPrompt(p.name, "reply OK"); got != session.InitialPromptFailed {
		t.Errorf("typeInitialPrompt = %q, want failed", got)
	}
	if took := time.Since(start); took >= initialInstallBudget/2 {
		t.Errorf("the stopped prompt still waited %s", took)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}

func TestKiroInjectionIsRefusedWhileTheLaunchInstalls(t *testing.T) {
	p, _ := newInstallPane(t, "kiroinject")
	bootWaitBudget = 50 * time.Millisecond
	err := injectSessionPrompt(p.name, "reply OK", agents.Origin{Kind: agents.OriginNotice})
	if !errors.Is(err, errStillBooting) {
		t.Errorf("injectSessionPrompt = %v, want the still-starting refusal", err)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}

// A halt during the install drops the prompt at once. The halt ends the only tmux server, so the
// next launch gets the same pane id: nothing may be typed into it, and its own install must not
// keep the old prompt waiting.
func TestKiroInitialPromptIsNotTypedIntoTheNextLaunch(t *testing.T) {
	for name, installs := range map[string]bool{"ready": false, "installing": true} {
		t.Run(name, func(t *testing.T) {
			p, release := newInstallPane(t, "kirohalt"+name)
			initialReadyBudget, initialInstallBudget = time.Minute, time.Minute
			got := filepath.Join(t.TempDir(), "next")
			p.onFirstPause = func() {
				if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
					t.Fatal(err)
				}
				release()
				script := `echo 'ask a question or describe a task'; read -r line; echo "$line" >"$GOT"; sleep 60`
				if out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", p.tn, "-x", "200", "-y", "50",
					"-e", "GOT="+got, "bash --norc -c "+session.ShellQuote(script)); err != nil {
					t.Fatalf("tmux new-session: %v %s", err, out)
				}
				p.waitPane("ask a question")
				if installs {
					t.Cleanup(kiro.HoldPaneInstall(tmuxx.SessionPaneID(p.tn)))
				}
			}
			start := time.Now()
			if state := typeInitialPrompt(p.name, "reply OK"); state != session.InitialPromptFailed {
				t.Errorf("typeInitialPrompt = %q, want failed", state)
			}
			if took := time.Since(start); took >= initialReadyBudget/2 {
				t.Errorf("the dropped prompt still waited %s", took)
			}
			if err := tmuxx.Run("send-keys", "-t", tmuxx.SessionPaneID(p.tn), "SENTINEL", "Enter"); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
				b, _ := os.ReadFile(got)
				if strings.HasSuffix(string(b), "\n") {
					if line := strings.TrimSpace(string(b)); line != "SENTINEL" {
						t.Errorf("the next launch read %q", line)
					}
					return
				}
				if time.Now().After(deadline) {
					t.Fatal("the next launch read no line")
				}
			}
		})
	}
}

// onComposerFrame runs do once, on the first read that shows the composer: after the wait has
// looked at a stop and an install, and before the keys go in.
func onComposerFrame(t *testing.T, do func()) {
	t.Helper()
	prev := captureBootPane
	t.Cleanup(func() { captureBootPane = prev })
	done := false
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		s, err := prev(ctx, pane)
		if !done && strings.Contains(s, "ask a question") {
			done = true
			do()
		}
		return s, err
	}
}

func TestKiroInitialPromptIsDroppedByAStopRightBeforeTheKeys(t *testing.T) {
	p, release := newInstallPane(t, "kirolatestop")
	p.onFirstPause = func() {
		release()
		p.finishBoot()
	}
	onComposerFrame(t, func() { noteStop(p.name) })
	if got := typeInitialPrompt(p.name, "reply OK"); got != session.InitialPromptFailed {
		t.Errorf("typeInitialPrompt = %q, want failed", got)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}

func TestKiroInitialPromptIsRefusedByAnInstallRightBeforeTheKeys(t *testing.T) {
	p, release := newInstallPane(t, "kirolateinstall")
	release()
	p.finishBoot()
	onComposerFrame(t, func() { t.Cleanup(kiro.HoldPaneInstall(p.pane)) })
	if got := typeInitialPrompt(p.name, "reply OK"); got != session.InitialPromptFailed {
		t.Errorf("typeInitialPrompt = %q, want failed", got)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}

func TestInjectFailureReasonForABootingSession(t *testing.T) {
	if got := injectFailureReason(errStillBooting); !strings.Contains(got, "起動中") && !strings.Contains(got, "still starting") {
		t.Errorf("injectFailureReason = %q", got)
	}
}
