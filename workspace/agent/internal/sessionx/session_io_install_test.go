package sessionx

import (
	"context"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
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

func TestKiroInitialPromptIsDroppedByAStopDuringTheInstall(t *testing.T) {
	p, release := newInstallPane(t, "kirostop")
	p.onFirstPause = func() {
		noteStop(p.name)
		release()
		p.finishBoot()
	}
	if got := typeInitialPrompt(p.name, "reply OK"); got != session.InitialPromptFailed {
		t.Errorf("typeInitialPrompt = %q, want failed", got)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}

func TestKiroInjectionIsRefusedWhileTheLaunchInstalls(t *testing.T) {
	p, _ := newInstallPane(t, "kiroinject")
	err := injectSessionPrompt(p.name, "reply OK", agents.Origin{Kind: agents.OriginNotice})
	if !errors.Is(err, errStillBooting) {
		t.Errorf("injectSessionPrompt = %v, want the still-starting refusal", err)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}
