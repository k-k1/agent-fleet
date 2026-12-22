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

	"golang.org/x/sys/unix"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// agyBootLoop records in $GOT.boot what the pane receives until $FLAG exists. A read that times
// out in the middle of a line still consumes the bytes it got: b keeps them for the rest of the
// line, IFS= keeps a space at the cut, and what is left when the flag ends the loop is recorded.
const agyBootLoop = `echo "$FIRST"; b=; while [ ! -e "$FLAG" ]; do ` +
	`if IFS= read -r -t 0.05 l; then echo "$b$l" >>"$GOT.boot"; b=; else b=$b$l; fi; done; ` +
	`[ -z "$b" ] || echo "$b" >>"$GOT.boot"; `

// The flag can appear while b holds the start of a line whose rest the boot loop never reads: that
// start was typed into the boot all the same. A pipe, not a pane, so that the cut is certain.
func TestAgyBootLoopRecordsALineCutByTheBootsEnd(t *testing.T) {
	dir := t.TempDir()
	flag, got := filepath.Join(dir, "flag"), filepath.Join(dir, "got")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "--norc", "-c", agyBootLoop)
	cmd.Env = append(os.Environ(), "FIRST=boot", "FLAG="+flag, "GOT="+got)
	cmd.Stdin = r
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("MUT"); err != nil {
		t.Fatal(err)
	}
	// An empty pipe means read holds the bytes, so the flag cannot get in front of them.
	for ctx.Err() == nil {
		n, err := unix.IoctlGetInt(int(r.Fd()), unix.TIOCINQ)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(got + ".boot"); string(b) != "MUT\n" {
		t.Errorf("the boot recorded %q, want the cut line", b)
	}
}

// newAgyPane is an agy session whose pane shows first until finishBoot, then the composer footer.
// What is typed before that lands in the file bootTyped reads.
func newAgyPane(t *testing.T, name, first string) *bootPane {
	t.Helper()
	return newAgyPaneIn(t, name, first, false)
}

// newAgyPaneIn is newAgyPane; withHelper puts the agy pane second in its window, behind a helper
// shell, and selected, so that the window's first pane is not the one the keys go to.
func newAgyPaneIn(t *testing.T, name, first string, withHelper bool) *bootPane {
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
	script := agyBootLoop +
		`clear; echo '? for shortcuts      Gemini · high'; : >"$FLAG.booted"; read -r line; echo "$line" >"$GOT"; sleep 60`
	env := []string{"-e", "FIRST=" + first, "-e", "FLAG=" + p.flag, "-e", "GOT=" + p.got}
	start := "bash --norc -c " + session.ShellQuote(script)
	var out []byte
	var err error
	if withHelper {
		if out, err = tmuxx.CombinedOutput("new-session", "-d", "-s", p.tn, "-x", "200", "-y", "50", "sleep 600"); err == nil {
			out, err = tmuxx.CombinedOutput(append(append([]string{"split-window", "-t", session.ExactTarget(p.tn) + ":"}, env...), start)...)
		}
	} else {
		out, err = tmuxx.CombinedOutput(append(append([]string{"new-session", "-d", "-s", p.tn, "-x", "200", "-y", "50"}, env...), start)...)
	}
	if err != nil {
		t.Fatalf("tmux: %v %s", err, out)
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

// bootTyped is what the pane's boot phase has received once it contains want, or after ten
// seconds: the child appends a line some time after tmux took the keys, so a wait is what tells a
// send that typed nothing from one whose line has not landed yet.
func (p *bootPane) bootTyped(want string) string {
	p.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(p.got + ".boot")
		if strings.Contains(string(b), want) || time.Now().After(deadline) {
			return strings.TrimSpace(string(b))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// noneTypedInBoot types a sentinel into the boot phase and checks it is the first line there: a
// refused send put nothing before it.
func (p *bootPane) noneTypedInBoot() {
	p.t.Helper()
	if err := tmuxx.Run("send-keys", "-t", p.pane, "SENTINEL", "Enter"); err != nil {
		p.t.Fatal(err)
	}
	if got := p.bootTyped("SENTINEL"); got != "SENTINEL" {
		p.t.Errorf("the boot phase received %q, want only the sentinel", got)
	}
}

func TestAgySendRefusesASignInThatOutlastsTheWait(t *testing.T) {
	p := newAgyPane(t, "agysignin", "Signing in...")
	bootWaitBudget = 50 * time.Millisecond
	w := p.send()
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session_starting") {
		t.Errorf("/input = %d %s, want 409 session_starting", w.Code, w.Body.String())
	}
	p.noneTypedInBoot()
}

// An unreadable composer alone is no proof of a boot: a dialog hides it too, and the send goes on.
func TestAgySendIsTypedWhenTheComposerIsMerelyUnreadable(t *testing.T) {
	p := newAgyPane(t, "agydialog", "Allow this tool call? (y/n)")
	bootWaitBudget = 50 * time.Millisecond
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.bootTyped("reply OK"); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q, want the prompt", got)
	}
}

func TestAgySendWaitsOutTheSignIn(t *testing.T) {
	p := newAgyPane(t, "agywait", "Signing in...")
	p.onFirstPause = p.finishBoot
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.read(); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q after its boot, want the prompt", got)
	}
	if got := p.bootTyped(""); got != "" {
		t.Errorf("typed into the boot: %q", got)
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

// A helper pane beside the session's own closing during the wait is no launch change: the keys go
// to the pane the send resolved, which the window's first pane is not.
func TestSendFollowsItsOwnPaneNotTheWindowsFirst(t *testing.T) {
	p := newAgyPaneIn(t, "agyhelper", "Signing in...", true)
	helper, err := tmuxx.Output("list-panes", "-t", session.ExactTarget(p.tn), "-F", "#{pane_id}")
	if err != nil || len(strings.Fields(string(helper))) != 2 || strings.Fields(string(helper))[0] == p.pane {
		t.Fatalf("panes = %q, %v; want the helper first and %s second", helper, err, p.pane)
	}
	closed := strings.Fields(string(helper))[0]
	p.onFirstPause = func() {
		if err := tmuxx.Run("kill-pane", "-t", closed); err != nil {
			t.Error(err)
		}
		p.finishBoot()
	}
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.read(); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q, want the prompt", got)
	}
}

// A relaunch that lands after the wait's last look at the launch and before the screen is read
// shows a composer that is the new launch's: the keys must not go into it.
func TestSendRechecksTheLaunchRightBeforeTheKeys(t *testing.T) {
	p := newAgyPane(t, "agyswap", "Signing in...")
	next := filepath.Join(t.TempDir(), "next")
	prev := captureBootPane
	swapped := false
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		if !swapped {
			swapped = true
			if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)); err != nil {
				t.Error(err)
			}
			var out []byte
			var err error
			// Retried: the last session's end takes the server with it, which may still be exiting.
			for i := 0; i < 100; i++ {
				if out, err = tmuxx.CombinedOutput("new-session", "-d", "-s", p.tn, "-x", "200", "-y", "50", "-e", "NEXT="+next,
					`bash --norc -c 'echo "? for shortcuts      Gemini · high"; read -r line; echo "$line" >"$NEXT"; sleep 60'`); err == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if err != nil {
				t.Errorf("tmux new-session: %v %s", err, out)
			}
			if tmuxx.SessionPaneID(p.tn) != p.pane {
				t.Errorf("the new launch has pane %s, want the old id %s", tmuxx.SessionPaneID(p.tn), p.pane)
			}
			for deadline := time.Now().Add(time.Minute); !strings.Contains(tmuxx.CapturePane(p.tn), "? for shortcuts"); time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the new launch never drew its composer")
				}
			}
		}
		return prev(ctx, pane)
	}
	t.Cleanup(func() { captureBootPane = prev })
	w := p.send()
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session_starting") {
		t.Errorf("/input = %d %s, want 409 session_starting", w.Code, w.Body.String())
	}
	if err := tmuxx.Run("send-keys", "-t", p.tn, "SENTINEL", "Enter"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if b, _ := os.ReadFile(next); strings.HasSuffix(string(b), "\n") {
			if line := strings.TrimSpace(string(b)); line != "SENTINEL" {
				t.Errorf("the new launch read %q, want nothing typed", line)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the new launch read no line")
		}
	}
}

// With remain-on-exit tmux keeps the pane of an ended launch, listed with its old pid: the wait
// still ends, instead of holding the send to the cap on a screen that will never get a composer.
func TestSendDoesNotWaitOutADeadPaneTmuxKeeps(t *testing.T) {
	p := newAgyPane(t, "agydead", "Signing in...")
	bootWaitBudget = time.Minute
	p.onFirstPause = func() {
		if err := tmuxx.Run("set-option", "-w", "-t", p.pane, "remain-on-exit", "on"); err != nil {
			t.Error(err)
		}
		pid, err := tmuxx.Output("display-message", "-p", "-t", p.pane, "#{pane_pid}")
		if err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("kill", strings.TrimSpace(string(pid))).Run(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			dead, _ := tmuxx.Output("display-message", "-p", "-t", p.pane, "#{pane_dead}")
			if strings.TrimSpace(string(dead)) == "1" {
				return
			}
			if time.Now().After(deadline) {
				t.Error("the pane never died")
				return
			}
		}
	}
	start := time.Now()
	w := p.send()
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the send waited %s on a dead pane", took)
	}
	if w.Code != http.StatusConflict {
		t.Errorf("/input = %d %s, want a refusal", w.Code, w.Body.String())
	}
}

// A launch read that does not answer costs its own short deadline, not the wait's budget: the
// composer of a running CLI is read, and the send goes out, as it did before the launch was read.
func TestSendDoesNotLetAStalledLaunchReadUseTheBudget(t *testing.T) {
	p := newAgyPane(t, "agystall", "? for shortcuts      Gemini · high")
	bootWaitBudget = time.Minute
	finalLookTimeout = 200 * time.Millisecond
	prev := paneLaunchOf
	t.Cleanup(func() { paneLaunchOf = prev })
	paneLaunchOf = func(ctx context.Context, tn, pane string) (string, bool, error) {
		<-ctx.Done()
		return "", false, ctx.Err()
	}
	start := time.Now()
	w := p.send()
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the send waited %s on a launch read", took)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.bootTyped("reply OK"); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q, want the prompt", got)
	}
}
