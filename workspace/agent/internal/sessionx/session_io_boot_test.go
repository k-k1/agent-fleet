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
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// bootPane is an opencode session whose pane shows first (a captured frame), discards what is
// typed until finishBoot, and then records the next line it reads.
type bootPane struct {
	t              *testing.T
	name, tn, pane string
	flag, got      string
	looks          int // times a send paused on a boot
	ctx            context.Context
	cancel         context.CancelFunc
	onFirstPause   func()
	ends           string // text of the booted screen, "" for the ready frame
}

func newBootPane(t *testing.T, name, first string, next ...string) *bootPane {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("needs tmux")
	}
	testguard.IsolateTmux(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	dir := t.TempDir()
	p := &bootPane{t: t, name: name, tn: session.TmuxName(name),
		flag: filepath.Join(dir, "flag"), got: filepath.Join(dir, "got")}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	t.Cleanup(p.cancel)
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindOpencode, Driver: session.DriverTUI})
	frames, err := filepath.Abs("../agents/opencode/testdata/boot")
	if err != nil {
		t.Fatal(err)
	}
	script := `cat "$FRAMES/` + first + `.txt"; while [ ! -e "$FLAG" ]; do read -r -t 0.05 lost; done; ` +
		`clear; cat "${NEXT:-$FRAMES/ready.txt}"; : >"$FLAG.booted"; read -r line; echo "$line" >"$GOT"; sleep 60`
	after := ""
	if len(next) > 0 {
		if after, err = filepath.Abs("../agents/opencode/testdata/" + next[0]); err != nil {
			t.Fatal(err)
		}
	}
	out, err := tmuxx.CombinedOutput("new-session", "-d", "-s", p.tn, "-x", "200", "-y", "50",
		"-e", "NEXT="+after, "-e", "FRAMES="+frames, "-e", "FLAG="+p.flag, "-e", "GOT="+p.got,
		// The exit recorder, as a comment: it is how tmuxx.LaunchPanePID finds a launch pane.
		"bash --norc -c "+session.ShellQuote(script)+" # "+session.ExitRecorder(name))
	if err != nil {
		t.Fatalf("tmux new-session: %v %s", err, out)
	}
	t.Cleanup(func() { _ = tmuxx.Run("kill-session", "-t", session.ExactTarget(p.tn)) })
	p.waitPane("╹▀")
	p.pane = tmuxx.SessionPaneID(p.tn)

	prevPause, prevBlocker, prevCapture := bootPause, sendBlocker, captureBootPane
	prevSend, prevInitial, prevPoll, prevLook := bootWaitBudget, initialReadyBudget, bootPollEvery, finalLookTimeout
	t.Cleanup(func() {
		bootPause, sendBlocker, captureBootPane = prevPause, prevBlocker, prevCapture
		bootWaitBudget, initialReadyBudget, bootPollEvery, finalLookTimeout = prevSend, prevInitial, prevPoll, prevLook
	})
	bootPollEvery = 10 * time.Millisecond
	bootPause = func(ctx context.Context, d time.Duration) bool {
		p.looks++
		if p.looks == 1 && p.onFirstPause != nil {
			p.onFirstPause()
		}
		return prevPause(ctx, d)
	}
	return p
}

// waitPane blocks until the pane shows want; the bound only keeps a broken test from hanging.
func (p *bootPane) waitPane(want string) {
	p.t.Helper()
	for deadline := time.Now().Add(time.Minute); !strings.Contains(tmuxx.CapturePane(p.tn), want); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			p.t.Fatalf("the pane never showed %q:\n%s", want, tmuxx.CapturePane(p.tn))
		}
	}
}

func (p *bootPane) finishBoot() {
	p.t.Helper()
	if err := os.WriteFile(p.flag, nil, 0o600); err != nil {
		p.t.Fatal(err)
	}
	want := "Build auto · Claude"
	if p.ends != "" {
		want = p.ends
	}
	p.waitPane(want)
	// The first frame may already show want: only this proves the discarding loop has ended, so
	// that nothing typed from here on is lost to it.
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(p.flag + ".booted"); err == nil {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatal("the pane never left its boot")
		}
	}
}

func (p *bootPane) send() *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/sessions/"+p.name+"/input", strings.NewReader(`{"prompt":"reply OK"}`)).WithContext(p.ctx)
	req.SetPathValue("name", p.name)
	w := httptest.NewRecorder()
	HandleSessionInput(w, req)
	return w
}

// read is the first line the booted pane read. A sentinel typed now is that line exactly when
// the send typed nothing.
func (p *bootPane) read() string {
	p.t.Helper()
	if _, err := os.Stat(p.flag); err != nil {
		p.finishBoot()
	}
	if err := tmuxx.Run("send-keys", "-t", p.pane, "SENTINEL", "Enter"); err != nil {
		p.t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(p.got)
		if strings.HasSuffix(string(b), "\n") {
			// A stop's own Escape keys sit in the line.
			return strings.TrimSpace(strings.ReplaceAll(string(b), "\x1b", ""))
		}
		if time.Now().After(deadline) {
			p.t.Fatal("the pane read no line")
		}
	}
}

func (p *bootPane) refused(w *httptest.ResponseRecorder, status int, code string) {
	p.t.Helper()
	if w.Code != status || !strings.Contains(w.Body.String(), code) {
		p.t.Errorf("/input = %d %s, want %d %s", w.Code, w.Body.String(), status, code)
	}
	if got := p.read(); got != "SENTINEL" {
		p.t.Errorf("the refused send typed: the pane read %q", got)
	}
}

// A send right after create reaches a TUI that is still starting and throws the input away: it
// must wait until the composer can take it.
func TestOpencodeSendWaitsOutTheBoot(t *testing.T) {
	p := newBootPane(t, "ocboot", "no-provider")
	p.onFirstPause = p.finishBoot
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if got := p.read(); !strings.HasPrefix(got, "reply OK") {
		t.Errorf("the pane read %q after its boot, want the prompt", got)
	}
}

// A boot longer than the wait is refused with a retryable error instead of typed into.
func TestOpencodeSendRefusesABootThatOutlastsTheWait(t *testing.T) {
	p := newBootPane(t, "ocslow", "no-provider")
	bootWaitBudget = 50 * time.Millisecond
	p.refused(p.send(), http.StatusConflict, "session_starting")
}

// What appears during the wait is read again before anything is typed.
func TestOpencodeSendRereadsItsGuardsAfterTheWait(t *testing.T) {
	t.Run("a modal", func(t *testing.T) {
		p := newBootPane(t, "ocmodal", "no-provider")
		p.onFirstPause = func() {
			p.finishBoot()
			sendBlocker = func(string) string { return "question" }
		}
		p.refused(p.send(), http.StatusConflict, "question_pending")
	})
	t.Run("a stop", func(t *testing.T) {
		p := newBootPane(t, "ocstop", "no-provider")
		p.onFirstPause = func() {
			req := httptest.NewRequest("POST", "/sessions/"+p.name+"/turn", strings.NewReader(`{"op":"interrupt"}`))
			req.SetPathValue("name", p.name)
			w := httptest.NewRecorder()
			HandleSessionTurn(w, req)
			if w.Code != http.StatusOK {
				t.Errorf("interrupt = %d %s", w.Code, w.Body.String())
			}
			p.finishBoot()
		}
		p.refused(p.send(), http.StatusConflict, "send_stopped")
	})
	t.Run("the caller gone", func(t *testing.T) {
		p := newBootPane(t, "ocgone", "no-provider")
		p.onFirstPause = func() { p.cancel(); p.finishBoot() }
		p.refused(p.send(), http.StatusRequestTimeout, "send_cancelled")
	})
	t.Run("the composer lock", func(t *testing.T) {
		p := newBootPane(t, "oclock", "no-provider")
		p.onFirstPause = func() {
			// The wait holds no lock, so a stop can take the pane meanwhile.
			unlock, ok := lockTerminal(p.name, 0)
			if !ok {
				t.Error("the boot wait holds the terminal lock")
			} else {
				unlock()
			}
			p.finishBoot()
		}
		p.send()
	})
}

// The caller can also leave during the last checks, after every earlier look at the context.
func TestOpencodeSendCancelledDuringTheLastLook(t *testing.T) {
	for _, during := range []string{"blocker", "capture"} {
		t.Run(during, func(t *testing.T) {
			p := newBootPane(t, "oclast"+during, "no-provider")
			booted := false
			p.onFirstPause = func() { p.finishBoot(); booted = true }
			if during == "blocker" {
				sendBlocker = func(string) string {
					if booted {
						p.cancel() // only the last look reads it after the boot
					}
					return ""
				}
			} else {
				reads := 0
				captureBootPane = func(ctx context.Context, pane string) (string, error) {
					s, err := tmuxx.CapturePaneIDContext(ctx, pane)
					if booted {
						if reads++; reads == 2 { // the wait's last look, then this one
							p.cancel()
						}
					}
					return s, err
				}
			}
			p.refused(p.send(), http.StatusRequestTimeout, "send_cancelled")
		})
	}
}

// Once a boot has been seen, a pane that cannot be read is not taken for a booted one.
func TestOpencodeSendRefusesAnUnreadablePaneAfterABoot(t *testing.T) {
	p := newBootPane(t, "ocblind", "no-provider")
	p.onFirstPause = func() {
		captureBootPane = func(context.Context, string) (string, error) { return "", context.DeadlineExceeded }
	}
	bootWaitBudget = 200 * time.Millisecond
	p.refused(p.send(), http.StatusConflict, "session_starting")
}

// The wait's budget reaches the pane read itself, not only the loop around it.
func TestOpencodeSendBoundsThePaneRead(t *testing.T) {
	p := newBootPane(t, "ochang", "no-provider")
	bootWaitBudget, finalLookTimeout = 50*time.Millisecond, 50*time.Millisecond
	p.onFirstPause = func() {}
	reads := 0
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		if reads++; reads == 1 {
			return tmuxx.CapturePaneIDContext(context.Background(), pane)
		}
		select { // a tmux that stopped answering
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			t.Error("the pane read was given no deadline")
			return "", context.DeadlineExceeded
		}
		return "", ctx.Err()
	}
	p.refused(p.send(), http.StatusConflict, "session_starting")
}

// The permission prompt is read on the pane the keys go to, even when another pane is active by
// then, and on the same snapshot as the boot.
func TestOpencodeSendReadsPermissionOnItsTargetPane(t *testing.T) {
	for _, switched := range []bool{false, true} {
		name := map[bool]string{false: "ocperm", true: "ocpermsw"}[switched]
		t.Run(name, func(t *testing.T) {
			p := newBootPane(t, name, "no-provider", "pane-permission.txt")
			p.ends = "Permission required"
			p.onFirstPause = func() {
				p.finishBoot()
				if switched {
					if out, err := tmuxx.CombinedOutput("split-window", "-t", p.pane, "sleep 60"); err != nil {
						t.Fatalf("split-window: %v %s", err, out)
					}
				}
			}
			sendBlocker = func(string) string { return "" } // the active pane shows no modal
			p.refused(p.send(), http.StatusConflict, "permission_pending")
		})
	}
}

// A blocker that does not answer keeps neither the wait nor the last look past their limits.
func TestOpencodeSendBoundsTheBlocker(t *testing.T) {
	for _, during := range []string{"wait", "last"} {
		t.Run(during, func(t *testing.T) {
			p := newBootPane(t, "ocslowmodal"+during, "no-provider")
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			hang := func() string {
				select { // a serve or tmux that stopped answering
				case <-release:
				case <-time.After(20 * time.Second):
					t.Error("the send waited on the blocker")
				}
				return ""
			}
			finalLookTimeout = 500 * time.Millisecond
			if during == "wait" {
				bootWaitBudget = 200 * time.Millisecond
				sendBlocker = func(string) string { return hang() }
			} else {
				booted := make(chan struct{})
				p.onFirstPause = func() { p.finishBoot(); close(booted) }
				sendBlocker = func(string) string {
					select {
					case <-booted:
						return hang()
					default:
						return ""
					}
				}
			}
			start := time.Now()
			w := p.send()
			if took := time.Since(start); took > 15*time.Second {
				t.Errorf("the send took %s", took)
			}
			p.refused(w, http.StatusConflict, "session_starting")
		})
	}
}

// A running TUI PaneMode cannot read (here a dialog) is not booting: no wait.
func TestOpencodeSendDoesNotWaitOnAnUnreadableComposer(t *testing.T) {
	p := newBootPane(t, "ocdlg", "dialog-model")
	blockers := 0
	sendBlocker = func(string) string { blockers++; return "" }
	if w := p.send(); w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s", w.Code, w.Body.String())
	}
	if p.looks != 0 || blockers != 0 {
		t.Errorf("a send that need not wait paused %d times and read the blocker %d times", p.looks, blockers)
	}
}

// The initial prompt's readiness reads are inside its budget too.
func TestOpencodeInitialPromptBoundsThePaneRead(t *testing.T) {
	p := newBootPane(t, "ocinithang", "no-provider")
	initialReadyBudget, finalLookTimeout = 50*time.Millisecond, 50*time.Millisecond
	captureBootPane = func(ctx context.Context, _ string) (string, error) {
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			t.Error("the pane read was given no deadline")
		}
		return "", context.DeadlineExceeded
	}
	typeInitialPrompt(p.name, "reply OK")
}

// The last look refuses a screen it cannot read, a boot seen or not: what it would have shown,
// a permission prompt among it, is unknown.
func TestOpencodeSendRefusesAnUnreadableLastLook(t *testing.T) {
	// onSecondRead readies the pane, then fails the read after the readiness one: the last look.
	onSecondRead := func(p *bootPane, fail func(context.Context) error) {
		p.finishBoot()
		reads := 0
		captureBootPane = func(ctx context.Context, pane string) (string, error) {
			if reads++; reads == 2 {
				return "", fail(ctx)
			}
			return tmuxx.CapturePaneID(pane), nil
		}
	}
	failures := map[string]func(context.Context) error{
		"fails": func(context.Context) error { return errors.New("tmux failed") },
		"times out": func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}
	for how, fail := range failures {
		t.Run(how, func(t *testing.T) {
			p := newBootPane(t, "ocunread"+how[:1], "ready")
			onSecondRead(p, fail)
			finalLookTimeout = 200 * time.Millisecond
			p.refused(p.send(), http.StatusConflict, "session_starting")
		})
	}
	t.Run("initial prompt", func(t *testing.T) {
		p := newBootPane(t, "ocunreadinit", "ready")
		onSecondRead(p, failures["fails"])
		if got := typeInitialPrompt(p.name, "reply OK"); got != session.InitialPromptFailed {
			t.Errorf("typeInitialPrompt = %q, want failed", got)
		}
		if got := p.read(); got != "SENTINEL" {
			t.Errorf("the pane read %q, want nothing typed", got)
		}
	})
}

// The initial prompt does not fall back to typing into a boot it can see.
func TestOpencodeInitialPromptFailsOnABootThatOutlastsTheWait(t *testing.T) {
	p := newBootPane(t, "ocinit", "no-provider")
	initialReadyBudget = 50 * time.Millisecond
	if got := typeInitialPrompt(p.name, "reply OK"); got != session.InitialPromptFailed {
		t.Errorf("typeInitialPrompt = %q, want failed", got)
	}
	if got := p.read(); got != "SENTINEL" {
		t.Errorf("the pane read %q, want nothing typed", got)
	}
}
