package sessionx

// injectSessionPrompt (chat replies, Agent notices) waits for a starting CLI as /input does (#6400).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

var replyOrigin = agents.Origin{Kind: agents.OriginDiscord}

// wantNothingTyped checks a refused injection: the error, and that the pane read none of it.
func (p *bootPane) wantNothingTyped(err, want error) {
	p.t.Helper()
	if !errors.Is(err, want) {
		p.t.Errorf("injectSessionPrompt = %v, want %v", err, want)
	}
	if got := p.read(); got != "SENTINEL" {
		p.t.Errorf("the refused injection typed: the pane read %q", got)
	}
}

func TestInjectionWaitsOutTheBoot(t *testing.T) {
	p := newBootPane(t, "injboot", "no-provider")
	p.onFirstPause = p.finishBoot
	if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); err != nil {
		t.Fatalf("injectSessionPrompt = %v", err)
	}
	if got := p.read(); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q after its boot, want the prompt", got)
	}
}

func TestInjectionRefusesABootThatOutlastsTheWait(t *testing.T) {
	p := newBootPane(t, "injslow", "no-provider")
	bootWaitBudget = 50 * time.Millisecond
	p.wantNothingTyped(injectSessionPrompt(p.name, "reply OK", replyOrigin), errStillBooting)
}

// What appears during the wait is read again before anything is typed.
func TestInjectionRereadsItsGuardsAfterTheWait(t *testing.T) {
	for _, c := range []struct {
		name   string
		origin agents.Origin
		during func(t *testing.T, p *bootPane)
		want   error
	}{
		{"a question", replyOrigin, func(t *testing.T, p *bootPane) {
			sendBlocker = func(string) string { return "question" }
		}, errInjectQuestionPending},
		{"a permission prompt", replyOrigin, func(t *testing.T, p *bootPane) {
			sendBlocker = func(string) string { return "permission" }
		}, errInjectDecisionPending},
		{"a stop", replyOrigin, func(t *testing.T, p *bootPane) {
			noteStop(p.name)
		}, errInjectStopped},
		{"a stop-after-turn arm", noticeOrigin, func(t *testing.T, p *bootPane) {
			armStop(t, p.name, time.Now())
		}, errInjectStopArmed},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newBootPane(t, "injguard", "no-provider")
			p.onFirstPause = func() {
				p.finishBoot()
				c.during(t, p)
			}
			p.wantNothingTyped(injectSessionPrompt(p.name, "reply OK", c.origin), c.want)
		})
	}
}

// A stop that lands after the wait, on the last look before the keys, still holds the text back.
func TestInjectionIsDroppedByAStopRightBeforeTheKeys(t *testing.T) {
	p, release := newInstallPane(t, "injlatestop")
	p.onFirstPause = func() {
		release()
		p.finishBoot()
	}
	composers := 0
	prev := captureBootPane
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		s, err := prev(ctx, pane)
		// The first composer read ends the wait; the stop comes after it.
		if strings.Contains(s, "ask a question") {
			if composers++; composers == 1 {
				defer noteStop(p.name)
			}
		}
		return s, err
	}
	t.Cleanup(func() { captureBootPane = prev })
	p.wantNothingTyped(injectSessionPrompt(p.name, "reply OK", replyOrigin), errInjectStopped)
}

// A kind that waits for its composer (kiro, agy, copilot, cursor) waits on this path too.
func TestInjectionWaitsOutAShortInstall(t *testing.T) {
	p, release := newInstallPane(t, "injinstall")
	p.onFirstPause = func() {
		release()
		p.finishBoot()
	}
	if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); err != nil {
		t.Fatalf("injectSessionPrompt = %v", err)
	}
	if got := p.read(); got != "reply OK" {
		t.Errorf("the pane read %q, want the prompt", got)
	}
}

func TestInjectionIsRefusedWhenTheSessionEndsDuringTheWait(t *testing.T) {
	p := newBootPane(t, "injgone", "no-provider")
	bootWaitBudget = 200 * time.Millisecond
	p.onFirstPause = func() {
		if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
			t.Fatal(err)
		}
	}
	if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errInjectNotRunning) {
		t.Errorf("injectSessionPrompt = %v, want errInjectNotRunning", err)
	}
}

// A relaunch during the wait gives the session another pane: the keys must not follow the old one.
func TestInjectionIsRefusedWhenTheSessionIsRelaunchedDuringTheWait(t *testing.T) {
	// A kind that only waits for its composer has no last look that would stop the keys.
	p, release := newInstallPane(t, "injrelaunch")
	bootWaitBudget = 200 * time.Millisecond
	p.onFirstPause = func() {
		release()
		// Another session keeps the server, so the relaunch gets a new pane id.
		for _, args := range [][]string{
			{"new-session", "-d", "-s", "keep", "sleep 60"},
			{"kill-session", "-t", session.ExactTarget(p.tn)},
			{"new-session", "-d", "-s", p.tn, "sleep 60"},
		} {
			if out, err := tmuxx.CombinedOutput(args...); err != nil {
				t.Fatalf("tmux %v: %v %s", args, err, out)
			}
		}
	}
	if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errStillBooting) {
		t.Errorf("injectSessionPrompt = %v, want errStillBooting", err)
	}
}

func TestInjectStoppedReasonIsNotGeneric(t *testing.T) {
	got := injectFailureReason(errInjectStopped)
	if !strings.Contains(got, "停止された") && !strings.Contains(got, "was stopped") {
		t.Errorf("injectFailureReason = %q", got)
	}
}
