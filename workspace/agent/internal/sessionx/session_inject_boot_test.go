package sessionx

// injectSessionPrompt (chat replies, Agent notices) waits for a starting CLI as /input does (#6400).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	p := newBootPane(t, "injlatestop", "no-provider")
	p.onFirstPause = p.finishBoot
	ready := 0
	prev := captureBootPane
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		s, err := prev(ctx, pane)
		// The first ready screen ends the wait; the second one is the last look's.
		if strings.Contains(s, "Build auto · Claude") {
			if ready++; ready == 2 {
				noteStop(p.name)
			}
		}
		return s, err
	}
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

// A relaunch during the wait must not get the text, whether or not it has the old pane's id.
func TestInjectionIsRefusedWhenTheSessionIsRelaunchedDuringTheWait(t *testing.T) {
	for name, keepServer := range map[string]bool{"another pane id": true, "the same pane id": false} {
		t.Run(name, func(t *testing.T) {
			// A kind that only waits for its composer has no last look that would stop the keys.
			p, release := newInstallPane(t, "injrelaunch")
			bootWaitBudget = 200 * time.Millisecond
			got := filepath.Join(t.TempDir(), "next")
			p.onFirstPause = func() {
				release()
				if keepServer {
					if out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", "keep", "sleep 60"); err != nil {
						t.Fatalf("tmux: %v %s", err, out)
					}
				}
				if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
					t.Fatal(err)
				}
				// Retried: the last session's end takes the server with it, which may still be exiting.
				var out []byte
				var err error
				for i := 0; i < 100; i++ {
					if out, err = tmuxx.CombinedOutput("new-session", "-d", "-s", p.tn, "-e", "GOT="+got,
						`bash --norc -c 'read -r line; echo "$line" >"$GOT"; sleep 60'`); err == nil {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if err != nil {
					t.Fatalf("tmux new-session: %v %s", err, out)
				}
				if same := tmuxx.SessionPaneID(p.tn) == p.pane; same == keepServer {
					t.Fatalf("relaunched pane id same = %v", same)
				}
			}
			if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errStillBooting) {
				t.Errorf("injectSessionPrompt = %v, want errStillBooting", err)
			}
			if err := tmuxx.Run("send-keys", "-t", p.tn, "SENTINEL", "Enter"); err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
				if b, _ := os.ReadFile(got); strings.HasSuffix(string(b), "\n") {
					if line := strings.TrimSpace(string(b)); line != "SENTINEL" {
						t.Errorf("the next launch read %q, want nothing typed", line)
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

// The terminal lock is a wait after the boot's: the launch is checked again under it.
func TestInjectionIsRefusedWhenTheSessionEndsRightBeforeTheKeys(t *testing.T) {
	p := newBootPane(t, "injlategone", "no-provider")
	p.finishBoot()
	// Another session keeps the server up, so the send gets as far as its guard.
	if out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", "keep", "sleep 60"); err != nil {
		t.Fatalf("tmux: %v %s", err, out)
	}
	unlock, ok := lockTerminal(p.name, time.Second)
	if !ok {
		t.Fatal("lock")
	}
	ready := make(chan struct{})
	var once sync.Once
	prev := captureBootPane
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		once.Do(func() { close(ready) })
		return prev(ctx, pane)
	}
	done := make(chan error, 1)
	go func() { done <- injectSessionPrompt(p.name, "reply OK", replyOrigin) }()
	<-ready // the wait's read: the check after it passes, and the send blocks on the lock
	time.Sleep(200 * time.Millisecond)
	if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := <-done; !errors.Is(err, errInjectNotRunning) {
		t.Errorf("injectSessionPrompt = %v, want errInjectNotRunning", err)
	}
}

func TestInjectStoppedReasonIsNotGeneric(t *testing.T) {
	got := injectFailureReason(errInjectStopped)
	if !strings.Contains(got, "停止された") && !strings.Contains(got, "was stopped") {
		t.Errorf("injectFailureReason = %q", got)
	}
}
