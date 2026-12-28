package sessionx

// injectSessionPrompt (chat replies, Agent notices) waits for a starting CLI as /input does (#6400).

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

var replyOrigin = agents.Origin{Kind: agents.OriginDiscord}

// hookedWaitBudget is for a test that acts on the first pause: the pane reads before that pause
// spend the budget too, and on a loaded host a short one ran out before the hook ran. Each such
// wait ends on its own once it has seen the launch change.
const hookedWaitBudget = time.Minute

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
	bootWaitBudget = hookedWaitBudget
	p.onFirstPause = func() {
		if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
			t.Fatal(err)
		}
	}
	if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errInjectNotRunning) {
		t.Errorf("injectSessionPrompt = %v, want errInjectNotRunning", err)
	}
}

// endServer ends the pane's session, the server's only one, and returns once the server has
// stopped serving. It exits after kill-session has returned, and a new-session that still reaches
// it succeeds there with a new pane id instead of the old one.
func (p *bootPane) endServer() {
	p.t.Helper()
	if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
		p.t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		// Only tmux saying there is no server counts: a call that timed out on a loaded host
		// fails too, with the server still there.
		out, err := tmuxx.CombinedOutput("list-sessions")
		if err != nil && tmuxx.SaysAbsent(string(out)) {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("the tmux server never exited: %v %s", err, out)
		}
	}
}

// startAgain is new-session under the ended session's name, retried in case tmux refuses the
// first client after a server's exit.
func (p *bootPane) startAgain(args ...string) {
	p.t.Helper()
	args = append([]string{"new-session", "-d", "-s", p.tn}, args...)
	var out []byte
	var err error
	for i := 0; i < 100; i++ {
		if out, err = tmuxx.CombinedOutput(args...); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	p.t.Fatalf("tmux new-session: %v %s", err, out)
}

// relaunch ends the session and starts it again, with the old pane id or (keepServer) a new one.
// The returned check reads the new launch's first line, which a sentinel typed now is exactly when
// the injection typed nothing.
func (p *bootPane) relaunch(keepServer bool) (untyped func()) {
	p.t.Helper()
	got := filepath.Join(p.t.TempDir(), "next")
	if keepServer {
		if out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", "keep", "sleep 60"); err != nil {
			p.t.Fatalf("tmux: %v %s", err, out)
		}
		if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
			p.t.Fatal(err)
		}
	} else {
		p.endServer()
	}
	p.startAgain("-e", "GOT="+got, `bash --norc -c 'read -r line; echo "$line" >"$GOT"; sleep 60'`)
	if same := tmuxx.SessionPaneID(p.tn) == p.pane; same == keepServer {
		p.t.Fatalf("relaunched pane id same = %v", same)
	}
	return func() {
		p.t.Helper()
		if err := tmuxx.Run("send-keys", "-t", p.tn, "SENTINEL", "Enter"); err != nil {
			p.t.Fatal(err)
		}
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
			if b, _ := os.ReadFile(got); strings.HasSuffix(string(b), "\n") {
				if line := strings.TrimSpace(string(b)); line != "SENTINEL" {
					p.t.Errorf("the next launch read %q, want nothing typed", line)
				}
				return
			}
			if time.Now().After(deadline) {
				p.t.Fatal("the next launch read no line")
			}
		}
	}
}

var relaunches = map[string]bool{"another pane id": true, "the same pane id": false}

// A tmux server does not exit while a client is connected to it, so a held connection makes the
// exit as late as a loaded host can.
func TestRelaunchWaitsForTheOldTmuxServer(t *testing.T) {
	p, _ := newInstallPane(t, "relaunchwait")
	sock, err := tmuxx.Output("display-message", "-p", "#{socket_path}")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("unix", strings.TrimSpace(string(sock)))
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(500*time.Millisecond, func() { _ = conn.Close() })
	p.relaunch(false)()
}

// A relaunch during the wait must not get the text, whether or not it has the old pane's id.
func TestInjectionIsRefusedWhenTheSessionIsRelaunchedDuringTheWait(t *testing.T) {
	for name, keepServer := range relaunches {
		t.Run(name, func(t *testing.T) {
			// A kind that only waits for its composer has no last look that would stop the keys.
			p, release := newInstallPane(t, "injrelaunch")
			bootWaitBudget = hookedWaitBudget
			var untyped func()
			p.onFirstPause = func() {
				release()
				untyped = p.relaunch(keepServer)
			}
			if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errStillBooting) {
				t.Errorf("injectSessionPrompt = %v, want errStillBooting", err)
			}
			untyped()
		})
	}
}

// onLastLook runs do once, on the second read of a ready screen: the first ends the wait, so the
// second is the last look's, under the terminal lock.
func onLastLook(t *testing.T, do func()) {
	t.Helper()
	prev := captureBootPane
	t.Cleanup(func() { captureBootPane = prev })
	ready := 0
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		s, err := prev(ctx, pane)
		if strings.Contains(s, "Build auto · Claude") {
			if ready++; ready == 2 {
				do()
			}
		}
		return s, err
	}
}

// A stop that lands on the last look still holds the text back.
func TestInjectionIsDroppedByAStopRightBeforeTheKeys(t *testing.T) {
	p := newBootPane(t, "injlatestop", "no-provider")
	p.onFirstPause = p.finishBoot
	onLastLook(t, func() { noteStop(p.name) })
	p.wantNothingTyped(injectSessionPrompt(p.name, "reply OK", replyOrigin), errInjectStopped)
}

// The launch is checked after the last look, which can outlast it.
func TestInjectionIsRefusedWhenTheLaunchEndsDuringTheLastLook(t *testing.T) {
	for name, keepServer := range relaunches {
		t.Run(name, func(t *testing.T) {
			p := newBootPane(t, "injlaterelaunch", "no-provider")
			p.onFirstPause = p.finishBoot
			var untyped func()
			onLastLook(t, func() { untyped = p.relaunch(keepServer) })
			if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errStillBooting) {
				t.Errorf("injectSessionPrompt = %v, want errStillBooting", err)
			}
			if untyped == nil {
				t.Fatal("the last look never ran")
			}
			untyped()
		})
	}
	t.Run("ended", func(t *testing.T) {
		p := newBootPane(t, "injlategone", "no-provider")
		p.onFirstPause = p.finishBoot
		onLastLook(t, func() {
			if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
				t.Fatal(err)
			}
		})
		if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errInjectNotRunning) {
			t.Errorf("injectSessionPrompt = %v, want errInjectNotRunning", err)
		}
	})
}

// The launch is the target pane's own process, not only its session.
func TestInjectionIsRefusedWhenThePaneIsRespawnedDuringTheWait(t *testing.T) {
	// A kind that only waits for its composer: no last look would refuse the new process.
	p, release := newInstallPane(t, "injrespawn")
	bootWaitBudget = hookedWaitBudget
	p.onFirstPause = func() {
		release()
		if out, err := tmuxx.CombinedOutput("respawn-pane", "-k", "-t", p.pane, "sleep 60"); err != nil {
			t.Fatalf("tmux respawn-pane: %v %s", err, out)
		}
	}
	if err := injectSessionPrompt(p.name, "reply OK", replyOrigin); !errors.Is(err, errStillBooting) {
		t.Errorf("injectSessionPrompt = %v, want errStillBooting", err)
	}
	// The held install is refused with the same error, so the error alone proves no respawn.
	if p.looks == 0 {
		t.Error("the send never paused, so the pane was not respawned")
	}
}

// The dialog checks read the session's selected pane, so the keys go only while the target is it.
func TestInjectionIsRefusedWhenTheTargetStopsBeingTheSessionsPane(t *testing.T) {
	for name, moves := range map[string]bool{"another pane selected": false, "moved to another session": true} {
		t.Run(name, func(t *testing.T) {
			p := newBootPane(t, "injsplit", "no-provider")
			p.onFirstPause = func() {
				p.finishBoot()
				cmds := [][]string{{"split-window", "-t", p.pane, "sleep 60"}}
				if moves {
					cmds = append(cmds, []string{"new-session", "-d", "-s", "keep", "sleep 60"},
						[]string{"move-pane", "-d", "-s", p.pane, "-t", "keep"})
				}
				for _, args := range cmds {
					if out, err := tmuxx.CombinedOutput(args...); err != nil {
						t.Fatalf("tmux %v: %v %s", args, err, out)
					}
				}
			}
			p.wantNothingTyped(injectSessionPrompt(p.name, "reply OK", replyOrigin), errStillBooting)
		})
	}
}

// A tmux that does not answer the launch check is not a session that ended, after the wait or
// right before the keys.
func TestInjectionIsRefusedAsStartingWhenTheLaunchCheckTimesOut(t *testing.T) {
	for name, hang := range map[string]func(t *testing.T, p *bootPane){
		"after the wait": func(t *testing.T, p *bootPane) {
			p.onFirstPause = func() {
				p.finishBoot()
				finalLookTimeout = time.Nanosecond
			}
		},
		"before the keys": func(t *testing.T, p *bootPane) {
			p.onFirstPause = p.finishBoot
			onLastLook(t, func() { finalLookTimeout = time.Nanosecond })
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newBootPane(t, "injhung", "no-provider")
			hang(t, p)
			p.wantNothingTyped(injectSessionPrompt(p.name, "reply OK", replyOrigin), errStillBooting)
		})
	}
}

func TestInjectStoppedReasonIsNotGeneric(t *testing.T) {
	got := injectFailureReason(errInjectStopped)
	if !strings.Contains(got, "停止された") && !strings.Contains(got, "was stopped") {
		t.Errorf("injectFailureReason = %q", got)
	}
}
