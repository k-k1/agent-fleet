package sessionx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// heldPrompt is the prompt the captured startup frames hold in their composer.
const heldPrompt = "reply with OK only"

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
	prevStyled := captureStyledPane
	t.Cleanup(func() { captureStyledPane = prevStyled })
	// Looked up at each read: a test that replaces captureBootPane later replaces both.
	captureStyledPane = func(ctx context.Context, pane string) (string, error) { return captureBootPane(ctx, pane) }
	submitCheckWindow, submitCheckEvery = 2*time.Second, 20*time.Millisecond
	submitSettle, heldEnterEvery = 300*time.Millisecond, 100*time.Millisecond
	enterObserve = 50 * time.Millisecond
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
	w := p.input(heldPrompt)
	if w.Code != http.StatusOK {
		t.Fatalf("/input = %d %s, want 200", w.Code, w.Body.String())
	}
	if got, want := p.keys(), heldPrompt+strings.Repeat(keyEnter, 3); got != want {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

func TestHeldSubmitIsErasedAndRefused(t *testing.T) {
	p := newHeldPane(t, "held-refused", heldUntil(t, 0))
	roomForASlowHost()
	// Further Enters stay on: a prompt still held after them is erased too.
	heldEnterEvery = 100 * time.Millisecond
	w := p.input(heldPrompt)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "session_starting") {
		t.Errorf("/input = %d %s, want 409 session_starting", w.Code, w.Body.String())
	}
	got := p.keys()
	if !strings.HasSuffix(got, keyErase) || strings.Count(got, keyErase) != 1 {
		t.Errorf("keys = %q, want the held text erased", got)
	}
}

// Text that was in the composer before this send is not this send's to erase.
func TestHeldSubmitKeepsADraftThatWasThere(t *testing.T) {
	held := startupFrame(t, "held")
	p := newHeldPane(t, "held-draft", func(string) string { return held })
	submitCheckWindow = 200 * time.Millisecond
	err := typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if !errors.Is(err, errSubmitLeft) || errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want the text reported as left in the composer", err)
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
	if w := p.input(heldPrompt); w.Code != http.StatusOK {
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
	if w := p.input(heldPrompt); w.Code != http.StatusOK {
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
	err := typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if !errors.Is(err, errSubmitStopped) || !errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want send_stopped with nothing typed", err)
	}
	if got := strings.Count(p.keys(), keyEnter); got != 1 {
		t.Errorf("%d Enters, want the one before the stop", got)
	}
}

func TestHeldNoticeIsReportedAsNotSubmitted(t *testing.T) {
	p := newHeldPane(t, "held-notice", heldUntil(t, 0))
	roomForASlowHost()
	err := injectSessionPrompt(p.name, heldPrompt, agents.Origin{Kind: agents.OriginNotice})
	if !errors.Is(err, errStillBooting) {
		t.Errorf("inject = %v, want the still-starting refusal", err)
	}
	if reason := injectFailureReason(err); reason != injectFailureReason(errStillBooting) {
		t.Errorf("chat reason = %q", reason)
	}
}

// Text that could not be erased is not sent a second time: a notice counts as sent, and a chat
// reply says where the text is.
func TestHeldTextLeftInTheBoxIsNotSentAgain(t *testing.T) {
	held := startupFrame(t, "held")
	p := newHeldPane(t, "held-left", func(string) string { return held })
	submitCheckWindow = 200 * time.Millisecond
	if err := injectSessionPrompt(p.name, heldPrompt, agents.Origin{Kind: agents.OriginNotice}); err != nil {
		t.Errorf("notice = %v, want it counted as sent", err)
	}
	err := injectSessionPrompt(p.name, heldPrompt, agents.Origin{})
	if !errors.Is(err, errSubmitLeft) || !errors.Is(err, errInjectTyped) {
		t.Errorf("reply = %v, want it reported as left in the composer", err)
	}
	if reason := injectFailureReason(err); !strings.Contains(reason, "入力欄に残っている") &&
		!strings.Contains(reason, "input box") {
		t.Errorf("chat reason = %q", reason)
	}
	session.WriteMeta(session.Meta{Name: "pp_sender", Dir: t.TempDir(), Kind: session.KindClaude})
	message := agents.PendingPeer{ID: "p1", From: "pp_sender", Intent: "notice", Message: "hello peer", QueuedAt: time.Now()}
	if err := agents.PutPendingPeer(p.name, message); err != nil {
		t.Fatal(err)
	}
	if deliverPendingPeer(p.name, message) {
		t.Error("peer delivery reported as delivered")
	}
	if !strings.Contains(p.keys(), "hello peer") {
		t.Fatal("the peer message was never typed")
	}
	if left := agents.PendingPeers(p.name); len(left) != 0 {
		t.Errorf("peer message put back in the spool: %v", left)
	}
}

// The member replaced the held draft in the terminal: it gets no Enter and no erase.
func TestHeldSubmitLeavesAReplacedDraftAlone(t *testing.T) {
	screen := heldUntil(t, 0)
	held := startupFrame(t, "held")
	looks := 0
	p := newHeldPane(t, "held-replaced", func(keys string) string {
		if strings.Contains(keys, keyEnter) {
			if looks++; looks > 1 {
				return strings.Replace(held, "❯ reply with OK only", "❯ something else", 1)
			}
		}
		return screen(keys)
	})
	submitCheckWindow, heldEnterEvery = time.Minute, time.Hour
	if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
		t.Errorf("err = %v, want the text reported as left", err)
	}
	if got, want := p.keys(), heldPrompt+keyEnter; got != want {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

// Erasing goes on only while the composer shows what is left of this send's text.
func TestHeldEraseStopsWhenTheScreenChanges(t *testing.T) {
	held := startupFrame(t, "held")
	for _, c := range []struct{ name, then string }{
		{"unreadable", ""},
		{"dialog", "Do you want to run this command?\n❯ 1. Yes\n  2. No\n"},
		{"replaced", strings.Replace(held, "❯ reply with OK only", "❯ something else", 1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			screen := heldUntil(t, 0)
			p := newHeldPane(t, "held-erase-"+c.name, func(keys string) string {
				if strings.Contains(keys, keyErase) {
					return c.then
				}
				return screen(keys)
			})
			submitCheckWindow, eraseBudget = 200*time.Millisecond, 10*time.Second
			if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
				t.Errorf("err = %v, want the text reported as left", err)
			}
			if got := strings.Count(p.keys(), keyErase); got != 1 {
				t.Errorf("%d erase rounds, want 1", got)
			}
		})
	}
}

// Seen held once, then a last look that fails: not reported as sent.
func TestHeldSubmitUnreadableAtTheEndIsNotSent(t *testing.T) {
	screen := heldUntil(t, 0)
	looks := 0
	p := newHeldPane(t, "held-blind", func(keys string) string {
		if strings.Contains(keys, keyEnter) {
			if looks++; looks > 1 {
				return ""
			}
		}
		return screen(keys)
	})
	submitCheckWindow, heldEnterEvery = 200*time.Millisecond, time.Hour
	if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
		t.Errorf("err = %v, want the text reported as left", err)
	}
}

// The chat stop button waits for the pane the send holds: no further Enter may go meanwhile.
func TestHeldSubmitIsNotEnteredWhileAStopWaits(t *testing.T) {
	screen := heldUntil(t, 3)
	var p *heldPane
	stopped := make(chan int, 1)
	asked := false
	p = newHeldPane(t, "held-chat-stop", nil)
	captureBootPane = paneScreen(p, func(keys string) string {
		if strings.Contains(keys, keyEnter) && !asked {
			asked = true
			before := stopMark(p.name)
			go func() {
				req := httptest.NewRequest("POST", "/sessions/"+p.name+"/turn", strings.NewReader(`{"op":"interrupt"}`))
				req.SetPathValue("name", p.name)
				w := httptest.NewRecorder()
				HandleSessionTurn(w, req)
				stopped <- w.Code
			}()
			for stopMark(p.name) == before {
				time.Sleep(time.Millisecond)
			}
		}
		return screen(keys)
	})
	submitCheckWindow = time.Minute
	w := p.input(heldPrompt)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "send_stopped") {
		t.Errorf("/input = %d %s, want 409 send_stopped", w.Code, w.Body.String())
	}
	<-stopped
	if got := strings.Count(p.keys(), keyEnter); got != 1 {
		t.Errorf("%d Enters, want the one before the stop", got)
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

// roomForASlowHost widens the watch and the erase for a test that needs a held prompt seen and
// erased: behind a window of a few hundred milliseconds and the 600 ms erase budget, a stall of a
// few hundred milliseconds after the Enter leaves no erase, so prompt_left_in_box and no further
// attempt. The watch presses no further Enter: each would be one more tmux command that, failing,
// ends the attempt with nothing erased. Call it after newHeldPane.
func roomForASlowHost() {
	submitCheckWindow, submitSettle = time.Second, time.Second
	eraseBudget, keyTimeout = 10*time.Second, 10*time.Second
	heldEnterEvery = time.Hour
}

// endWatchOnAFurtherEnter lets a watch run until it has entered the held prompt again, however long
// its reads take, and ends it on a later screen: behind a window of a few hundred milliseconds one
// slow read left no time for that Enter. An empty composer, which the pane shows until it has read
// the first Enter, is never taken for a submit. Call it after newHeldPane or retried.
func endWatchOnAFurtherEnter() {
	submitCheckWindow, submitSettle, heldEnterEvery = time.Minute, time.Minute, 100*time.Millisecond
	eraseBudget, keyTimeout = 10*time.Second, 10*time.Second
	press := pressKeys
	pressKeys = func(pane string, d time.Duration, keys ...string) error {
		submitCheckWindow = 0
		return press(pane, d, keys...)
	}
}

// entersSinceErase counts the Enters after the last erase. With no erase there was no second attempt
// of this one-line prompt to judge, which fails the test here.
func entersSinceErase(t *testing.T, keys string) int {
	t.Helper()
	i := strings.LastIndex(keys, keyErase)
	if i < 0 {
		t.Fatalf("keys = %q: the held prompt was never erased", keys)
	}
	return strings.Count(keys[i:], keyEnter)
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
	roomForASlowHost()
	initialHeldPause, initialHeldBudget = 10*time.Millisecond, time.Minute
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if state, reason := initialState(t, p.name); state == session.InitialPromptFailed {
		t.Errorf("initial prompt = %q / %q, want it delivered", state, reason)
	}
	if got := strings.Count(p.keys(), heldPrompt); got != 2 {
		t.Errorf("typed %d times, want 2", got)
	}
}

func TestHeldInitialPromptGivesUpWithAReason(t *testing.T) {
	p := newHeldPane(t, "held-initial-out", heldUntil(t, 0))
	roomForASlowHost()
	initialHeldPause, initialHeldBudget = 10*time.Millisecond, 2*time.Second
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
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
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if state, _ := initialState(t, p.name); state != session.InitialPromptFailed {
		t.Errorf("initial prompt = %q, want failed", state)
	}
	if got := strings.Count(p.keys(), heldPrompt); got != 1 {
		t.Errorf("typed %d times, want 1", got)
	}
}

// retried starts a launch prompt that copilot holds through the first attempt and runs during in
// the pause before the second.
func retried(t *testing.T, name string, screen func(keys string) string, during func(p *heldPane)) *heldPane {
	t.Helper()
	p := newHeldPane(t, name, screen)
	roomForASlowHost()
	initialHeldPause, initialHeldBudget = 10*time.Millisecond, 3*time.Second
	prev, nudge := bootPause, initialNudgePause
	t.Cleanup(func() { bootPause, initialNudgePause = prev, nudge })
	ran := false
	bootPause = func(ctx context.Context, d time.Duration) bool {
		if d == initialHeldPause && !ran {
			ran = true
			during(p)
		}
		return prev(ctx, d)
	}
	initialNudgePause = func() {}
	return p
}

// secondAttemptTakes is heldUntil with the Enter of an attempt after an erase taken, and then
// after the screen showing then.
func secondAttemptTakes(t *testing.T, then string) func(string) string {
	held := heldUntil(t, 0)
	return func(keys string) string {
		if i := strings.LastIndex(keys, keyErase); i >= 0 && strings.Contains(keys[i:], keyEnter) {
			return then
		}
		return held(keys)
	}
}

// A dialog the taken prompt opens gets no nudge: the retry's Enter is the only one.
func TestHeldInitialPromptIsNotNudgedIntoADialog(t *testing.T) {
	running := startupFrame(t, "taken-after-refusal")
	screen := secondAttemptTakes(t, running)
	dialog := false
	p := retried(t, "held-no-nudge", func(keys string) string {
		if dialog {
			return "Do you want to run this command?\n❯ 1. Yes\n  2. No\n"
		}
		return screen(keys)
	}, func(*heldPane) {})
	initialNudgePause = func() { dialog = true }
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	got := p.keys()
	if entersSinceErase(t, got) != 1 {
		t.Errorf("keys = %q: want one Enter after the last erase", got)
	}
}

// The launch ended while the prompt waited: nothing is typed into what took its pane.
func TestHeldInitialPromptIsNotTypedIntoAnotherLaunch(t *testing.T) {
	p := retried(t, "held-relaunch", heldUntil(t, 0), func(p *heldPane) {
		if err := tmuxx.Run("respawn-pane", "-k", "-t", p.pane,
			"bash --norc -c "+session.ShellQuote(`stty raw -echo; exec cat >>"$GOT"`)); err != nil {
			t.Fatal(err)
		}
	})
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if state, _ := initialState(t, p.name); state != session.InitialPromptFailed {
		t.Errorf("initial prompt = %q, want failed", state)
	}
	if got := strings.Count(p.keys(), heldPrompt); got != 1 {
		t.Errorf("typed %d times, want 1", got)
	}
}

// Somebody typing in the terminal, or a dialog there, is not typed over.
func TestHeldInitialPromptWaitsForAnEmptyComposer(t *testing.T) {
	draft := strings.Replace(startupFrame(t, "erased-after-refusal"), "\n❯", "\n❯ my own words", 1)
	for _, c := range []struct{ name, screen string }{
		{"draft", draft},
		{"dialog", "Do you want to run this command?\n❯ 1. Yes\n  2. No\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			screen := heldUntil(t, 0)
			busy := false
			p := retried(t, "held-busy-"+c.name, func(keys string) string {
				if busy {
					return c.screen
				}
				return screen(keys)
			}, func(*heldPane) { busy = true })
			initialHeldBudget = 300 * time.Millisecond
			deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
			if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "session_starting" {
				t.Errorf("initial prompt = %q / %q, want failed / session_starting", state, reason)
			}
			if got := strings.Count(p.keys(), heldPrompt); got != 1 {
				t.Errorf("typed %d times, want 1", got)
			}
		})
	}
}

// A queue delivery's ledger takes the turn the taken attempt starts, and not one that started
// between two attempts.
func TestHeldInitialPromptLedgerIsDisarmedBetweenAttempts(t *testing.T) {
	for _, c := range []struct {
		name    string
		between bool
	}{{"quiet", false}, {"other-turn", true}} {
		t.Run(c.name, func(t *testing.T) {
			var sid string
			turn := func() {
				status.PersistOpen(sid, "working", "p-"+c.name)
				status.PersistTurnEnd(sid, "idle")
			}
			p := retried(t, "held-ledger-"+c.name, secondAttemptTakes(t, startupFrame(t, "taken-after-refusal")), func(*heldPane) {
				if c.between {
					turn()
				}
			})
			m, _ := session.ReadMeta(p.name)
			sid = session.UUID(m.Dir, p.name)
			status.ArmFirstTurn(sid, true)
			deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
			if !c.between {
				turn()
			}
			if _, ok := status.ReadFirstTurn(sid); ok == c.between {
				t.Errorf("first turn reported = %v, want %v", ok, !c.between)
			}
		})
	}
}

// The budget ends the retries even when it runs out during a pause.
func TestHeldInitialPromptIsNotTypedPastItsBudget(t *testing.T) {
	p := retried(t, "held-late-budget", heldUntil(t, 0), func(*heldPane) { time.Sleep(time.Second) })
	initialHeldBudget = 600 * time.Millisecond
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if got := strings.Count(p.keys(), heldPrompt); got != 1 {
		t.Errorf("typed %d times, want 1", got)
	}
}

// Held text the launch prompt could not erase is reported as left there: not typed again, and no
// further Enter.
func TestHeldInitialPromptLeftInTheBoxIsReported(t *testing.T) {
	held := startupFrame(t, "held")
	p := retried(t, "held-left-launch", func(string) string { return held }, func(*heldPane) {})
	submitCheckWindow, heldEnterEvery = 100*time.Millisecond, time.Hour
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "prompt_left_in_box" {
		t.Errorf("initial prompt = %q / %q, want failed / prompt_left_in_box", state, reason)
	}
	if m, _ := session.ReadMeta(p.name); m.InitialPromptDetail != "" {
		t.Errorf("detail = %q, want none: the text was only not erased", m.InitialPromptDetail)
	}
	got := p.keys()
	if strings.Count(got, heldPrompt) != 1 || strings.Count(got, keyEnter) != 1 {
		t.Errorf("keys = %q, want the prompt and one Enter", got)
	}
}

// heldAs is the held frame with draft in the composer.
func heldAs(t *testing.T, draft string) string {
	t.Helper()
	held := startupFrame(t, "held")
	out := strings.Replace(held, "❯ "+heldPrompt, "❯ "+draft, 1)
	if out == held {
		t.Fatal("the frame does not hold the prompt")
	}
	return out
}

// A draft that was replaced before the refusal was first seen is not this send's: no Enter, no
// erase. A short one and one that only starts like the prompt alike.
func TestHeldSubmitLeavesAnotherDraftAlone(t *testing.T) {
	for name, draft := range map[string]string{"other": "something else", "shorter": "reply with OK"} {
		t.Run(name, func(t *testing.T) {
			before, other := startupFrame(t, "erased-after-refusal"), heldAs(t, draft)
			p := newHeldPane(t, "held-other-"+name, func(keys string) string {
				if strings.Contains(keys, keyEnter) {
					return other
				}
				return before
			})
			if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
				t.Errorf("err = %v, want the text reported as left", err)
			}
			if got, want := p.keys(), heldPrompt+keyEnter; got != want {
				t.Errorf("keys = %q, want %q", got, want)
			}
		})
	}
}

// The pane draws an accepted Enter late: no further Enter goes so close to the end of the window
// that what it did would not be seen, and a turn showing up after the erase keys is not reported
// as unsent.
func TestHeldSubmitTakenLateIsNotCalledUnsent(t *testing.T) {
	// The accepted prompt before the footer says "Working": its turn row, an empty composer.
	taken := strings.ReplaceAll(startupFrame(t, "taken-after-refusal"), "ctrl+c interrupt", "")
	screen := heldUntil(t, 0)
	p := newHeldPane(t, "held-taken-late", func(keys string) string {
		if strings.Contains(keys, keyErase) {
			return taken
		}
		return screen(keys)
	})
	submitCheckWindow = 200 * time.Millisecond
	err := typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if !errors.Is(err, errSubmitLeft) || errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want no claim that the prompt did not go", err)
	}
}

func TestHeldSubmitIsNotEnteredAtTheEndOfTheWindow(t *testing.T) {
	p := newHeldPane(t, "held-window-end", heldUntil(t, 0))
	submitCheckWindow, heldEnterEvery, enterObserve = 400*time.Millisecond, 250*time.Millisecond, 300*time.Millisecond
	_ = typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if got := p.keys(); strings.Count(got, keyEnter) != 1 {
		t.Errorf("keys = %q, want no Enter that could not be observed", got)
	}
}

// Emptied by hand under the refusal: nothing says it went.
func TestHeldSubmitEmptiedByHandIsNotReportedSent(t *testing.T) {
	screen := heldUntil(t, 0)
	empty := startupFrame(t, "erased-after-refusal")
	looks := 0
	p := newHeldPane(t, "held-emptied", func(keys string) string {
		if strings.Contains(keys, keyEnter) {
			if looks++; looks > 1 {
				return empty
			}
		}
		return screen(keys)
	})
	submitCheckWindow, submitSettle, heldEnterEvery = 500*time.Millisecond, 100*time.Millisecond, time.Hour
	if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
		t.Errorf("err = %v, want the text reported as left", err)
	}
}

// A further key that may not have arrived ends the recovery.
func TestHeldSubmitStopsAfterAKeyThatTimedOut(t *testing.T) {
	p := newHeldPane(t, "held-key-timeout", heldUntil(t, 0))
	keyTimeout = time.Nanosecond
	submitCheckWindow = time.Minute
	start := time.Now()
	if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
		t.Errorf("err = %v, want the text reported as left", err)
	}
	if took := time.Since(start); took > submitCheckWindow/2 {
		t.Errorf("gave up after %v, want at the first key that timed out", took)
	}
	if got, want := p.keys(), heldPrompt+keyEnter; got != want {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

// Somebody's next draft after the taken prompt is not nudged.
func TestHeldInitialPromptIsNotNudgedIntoAnotherDraft(t *testing.T) {
	// The turn is over: its row, and a draft the member typed since.
	done := strings.ReplaceAll(startupFrame(t, "taken-after-refusal"), "ctrl+c interrupt", "")
	next := strings.Replace(done, "\n❯\n", "\n❯ my next words\n", 1)
	if next == done {
		t.Fatal("the frame has no empty composer")
	}
	screen := secondAttemptTakes(t, startupFrame(t, "taken-after-refusal"))
	later := false
	p := retried(t, "held-next-draft", func(keys string) string {
		if later {
			return next
		}
		return screen(keys)
	}, func(*heldPane) {})
	initialNudgePause = func() { later = true }
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	got := p.keys()
	if entersSinceErase(t, got) != 1 {
		t.Errorf("keys = %q: want one Enter after the last erase", got)
	}
}

// A stop, or the end of the budget, that arrives during the retry's last look keeps it from
// typing.
func TestHeldInitialPromptRechecksAfterTheLastLook(t *testing.T) {
	for _, c := range []struct {
		name string
		then func(p *heldPane)
	}{
		{"stop", func(p *heldPane) { noteStopAsked(p.name) }},
		{"budget", func(*heldPane) { time.Sleep(initialHeldBudget) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			screen := heldUntil(t, 0)
			// After the pause, the send's look ahead reads the pane first and the retry's own
			// last look second: the event comes during that second read.
			again, looks := false, 0
			var p *heldPane
			p = retried(t, "held-recheck-"+c.name, func(keys string) string {
				if again {
					if looks++; looks == 2 {
						c.then(p)
					}
				}
				return screen(keys)
			}, func(*heldPane) { again = true })
			initialHeldBudget = 2 * time.Second
			deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
			if got := strings.Count(p.keys(), heldPrompt); got != 1 || looks < 2 {
				t.Errorf("typed %d times (%d looks after the pause), want 1", got, looks)
			}
		})
	}
}

// A further Enter that is slow to go out, or a stop right after it, does not cut short the time
// the pane is given to show what it did: an accepted prompt gets no erase keys. The watch runs on
// synctest's clock over a pane held in memory: against a real pane and the wall clock a busy host
// used up the 200 ms in which the further Enter may go.
func TestHeldSubmitWaitsOutALateDrawAfterEnteringAgain(t *testing.T) {
	held, running := startupFrame(t, "held"), startupFrame(t, "taken-after-refusal")
	gate, ok := submitGate(session.KindCopilot)
	if !ok {
		t.Fatal("no gate")
	}
	for _, c := range []struct {
		name    string
		slow    time.Duration
		stopped bool
	}{{"slow-key", 400 * time.Millisecond, false}, {"stop", 0, true}} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restoreSubmitSeams(t)
				submitCheckWindow, submitCheckEvery = 500*time.Millisecond, 20*time.Millisecond
				enterObserve, heldEnterEvery = 300*time.Millisecond, 100*time.Millisecond
				name := "held-late-draw-" + c.name
				// The pane holds the prompt until lag after the further Enter, then shows the turn.
				const lag = 150 * time.Millisecond
				var drawn time.Time
				var pressed []string
				captureBootPane = func(context.Context, string) (string, error) {
					if !drawn.IsZero() && !time.Now().Before(drawn) {
						return running, nil
					}
					return held, nil
				}
				pressKeys = func(_ string, _ time.Duration, keys ...string) error {
					time.Sleep(c.slow)
					pressed = append(pressed, keys...)
					drawn = time.Now().Add(lag)
					if c.stopped {
						noteStopAsked(name)
					}
					return nil
				}
				look := submitLook{emptyBox: true, refused: true}
				result, _ := watchSubmit(gate, name, "%1", heldPrompt, look, stopMark(name))
				if result != submitWent {
					t.Errorf("result = %d, want the prompt taken", result)
				}
				if got := strings.Join(pressed, ","); got != "Enter" {
					t.Errorf("further keys = %q, want one Enter", got)
				}
			})
		})
	}
}

// Until the Enter can have been drawn, a composer that holds more or less than this send's text
// under a standing refusal may still be the screen from before it: no verdict yet. Unless a turn
// or an empty composer shows later, it is reported as left, and gets no further key either way.
func TestHeldSubmitDoesNotJudgeADraftBeforeTheEnterIsDrawn(t *testing.T) {
	gate, ok := submitGate(session.KindCopilot)
	if !ok {
		t.Fatal("no submit gate")
	}
	held, running := startupFrame(t, "held"), startupFrame(t, "taken-after-refusal")
	partial := strings.Replace(held, heldPrompt, heldPrompt[:len("reply with")], 1)
	if partial == held || !gate.SubmitHeld(held) || !gate.SubmitHeld(partial) {
		t.Fatal("control: both frames read as held")
	}
	if draft, read := gate.ComposerDraft(partial); !read || gate.OwnDraft(heldPrompt, draft) || !gate.TurnRunning(running) {
		t.Fatalf("control: half-drawn draft %q read=%v, running turn=%v", draft, read, gate.TurnRunning(running))
	}
	noticeGone := strings.Replace(held, "! Managed account policy is still loading.", "● Ready.", 1)
	if draft, read := gate.ComposerDraft(noticeGone); !read || draft == "" || gate.Refused(noticeGone) {
		t.Fatalf("control: without the notice, draft %q read=%v", draft, read)
	}
	const unreadable = "" // later reads fail
	there, half := submitLook{refused: true}, submitLook{emptyBox: true, refused: true}
	for _, c := range []struct {
		name, screen, later string
		look                submitLook
		want                submitResult
	}{
		{"a draft that was there, taken", held, running, there, submitWent},
		{"a draft that was there, kept", held, held, there, submitLeft},
		{"the text half drawn, taken", partial, running, half, submitWent},
		{"the text half drawn, kept", partial, partial, half, submitLeft},
		{"the pane unreadable afterwards", held, unreadable, there, submitLeft},
		{"the notice gone, the draft still there", held, noticeGone, there, submitLeft},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				restoreSubmitSeams(t)
				submitCheckWindow, submitCheckEvery = 500*time.Millisecond, 20*time.Millisecond
				enterObserve, heldEnterEvery = 300*time.Millisecond, 100*time.Millisecond
				const lag = 150 * time.Millisecond
				start := time.Now()
				captureBootPane = func(context.Context, string) (string, error) {
					switch {
					case time.Since(start) < lag:
						return c.screen, nil
					case c.later == unreadable:
						return "", errors.New("no pane")
					}
					return c.later, nil
				}
				pressKeys = func(_ string, _ time.Duration, keys ...string) error {
					t.Errorf("further keys %q to a composer not known to hold this send alone", keys)
					return nil
				}
				name := "held-undrawn"
				result, _ := watchSubmit(gate, name, "%1", heldPrompt, c.look, stopMark(name))
				if result != c.want {
					t.Errorf("result = %d, want %d", result, c.want)
				}
				if took := time.Since(start); c.want == submitLeft && took < enterObserve {
					t.Errorf("given up after %v, before the Enter can have been drawn", took)
				}
			})
		})
	}
}

// A refusal drawn before the text it refused still answers this send.
func TestHeldSubmitRemembersARefusalSeenWithoutItsText(t *testing.T) {
	refused := startupFrame(t, "erased-after-refusal")
	clean := strings.Replace(refused, "! Managed account policy is still loading.", "● Ready.", 1)
	if clean == refused {
		t.Fatal("the frame has no refusal row")
	}
	p := newHeldPane(t, "held-refusal-only", func(keys string) string {
		if strings.Contains(keys, keyEnter) {
			return refused
		}
		return clean
	})
	submitCheckWindow, submitSettle = 300*time.Millisecond, 50*time.Millisecond
	if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
		t.Errorf("err = %v, want the prompt not reported as sent", err)
	}
}

// The looks before the erase share its budget: a slow one does not keep the pane past it.
// Which read gets which answer goes by order: a clock cannot tell the watch's last read from the
// erase's look ahead on a slow host.
func TestHeldEraseGivesUpOnASlowLook(t *testing.T) {
	held := startupFrame(t, "held")
	p := newHeldPane(t, "held-slow-look", heldUntil(t, 0))
	answer := captureBootPane
	// A pause as long as the window: the watch's first read is its last.
	submitCheckWindow, submitCheckEvery = 100*time.Millisecond, 100*time.Millisecond
	// Room on both sides: about a second for a late watch read before no look is started at all,
	// and about a second under sendLockWait.
	eraseBudget = 1500 * time.Millisecond
	prevPause := submitPause
	t.Cleanup(func() { submitPause = prevPause })
	entered := false // submitPause comes right before the Enter
	submitPause = func(d time.Duration) {
		prevPause(d)
		entered = true
	}
	looks := 0 // reads after the Enter
	var watched, by time.Time
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		if !entered {
			return answer(ctx, pane)
		}
		if looks++; looks == 1 {
			// Late on purpose: an erase given a whole budget from its own start would end
			// past the bound below.
			watched = time.Now()
			time.Sleep(100 * time.Millisecond)
			return held, nil
		}
		by, _ = ctx.Deadline()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(10 * time.Second):
			return held, nil
		}
	}
	start := time.Now()
	if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
		t.Errorf("err = %v, want the text reported as left", err)
	}
	if took := time.Since(start); took > sendLockWait {
		t.Errorf("held the pane for %v, want under %v", took, sendLockWait)
	}
	if looks != 2 {
		t.Fatalf("%d reads after the Enter, want the watch's one and the erase's look ahead", looks)
	}
	// The erase ends eraseBudget after the watch's window at the latest, and the watch's read
	// comes after that window: a bound no slow host can break.
	if by.IsZero() {
		t.Fatal("the look ahead has no deadline")
	}
	if latest := watched.Add(eraseBudget); by.After(latest) {
		t.Errorf("the look's deadline is %v past the budget", by.Sub(latest))
	}
	if got, want := p.keys(), heldPrompt+keyEnter; got != want {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

// The pane answers a read with the screen of when it was asked: a slow answer of a screen older
// than the Enter's effect does not get another Enter.
func TestHeldSubmitDoesNotEnterOnAnOldScreen(t *testing.T) {
	screen := heldUntil(t, 0)
	dialog := "Do you want to run this command?\n❯ 1. Yes\n  2. No\n"
	p := newHeldPane(t, "held-old-screen", nil)
	answer := paneScreen(p, screen)
	looks := 0
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		s, err := answer(ctx, pane)
		if b, _ := os.ReadFile(p.got); strings.Contains(string(b), keyEnter) {
			switch looks++; {
			case looks == 1: // taken now, but slow to arrive
				time.Sleep(200 * time.Millisecond)
			default:
				return dialog, nil
			}
		}
		return s, err
	}
	submitCheckWindow, enterObserve, heldEnterEvery = time.Second, 150*time.Millisecond, 100*time.Millisecond
	_ = typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if got, want := p.keys(), heldPrompt+keyEnter; got != want {
		t.Errorf("keys = %q, want %q", got, want)
	}
}

// atDefaultTiming is newHeldPane with the timings a send really has.
func atDefaultTiming(t *testing.T, name string, screen func(keys string) string) *heldPane {
	t.Helper()
	window, observe, every, settle, enter := submitCheckWindow, enterObserve, submitCheckEvery, submitSettle, heldEnterEvery
	p := newHeldPane(t, name, screen)
	submitCheckWindow, enterObserve, submitCheckEvery, submitSettle, heldEnterEvery = window, observe, every, settle, enter
	return p
}

// A further Enter that is slow to go out leaves no room to erase within the time the next send
// waits for the pane, with a stop asked for meanwhile as without: no erase starts, and the text
// is reported as left. The default timings are part of what is checked, so the send runs on
// synctest's clock: waiting for tmux does not move it, so a slow host does not use up the window
// before the further Enter can go. The screen turns on the send's own pause before its Enter, not
// on what the pane has read, which that clock does not wait for.
func TestHeldSubmitWithASlowEnterDoesNotHoldThePaneToErase(t *testing.T) {
	before, held := startupFrame(t, "erased-after-refusal"), startupFrame(t, "held")
	for name, stopped := range map[string]bool{"window": false, "stop": true} {
		t.Run(name, func(t *testing.T) {
			p := atDefaultTiming(t, "held-slow-enter-"+name, nil)
			entered, pause, press := false, submitPause, pressKeys
			t.Cleanup(func() { submitPause = pause })
			submitPause = func(d time.Duration) { pause(d); entered = true }
			captureBootPane = func(context.Context, string) (string, error) {
				if entered {
					return held, nil
				}
				return before, nil
			}
			pressKeys = func(pane string, d time.Duration, keys ...string) error {
				time.Sleep(950 * time.Millisecond)
				if stopped {
					noteStopAsked(p.name)
				}
				return press(pane, d, keys...)
			}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				if err := typeLineAndSubmit(p.name, p.pane, heldPrompt); !errors.Is(err, errSubmitLeft) {
					t.Errorf("err = %v, want the text reported as left", err)
				}
				if took := time.Since(start); took >= sendLockWait {
					t.Errorf("held the pane for %v, want under %v", took, sendLockWait)
				}
			})
			if got, want := p.keys(), heldPrompt+keyEnter+keyEnter; got != want {
				t.Errorf("keys = %q, want %q: the further Enter and no erase started with no room for it", got, want)
			}
		})
	}
}

// A read that hangs during the erase does not keep the pane past what the next send waits.
func TestHeldEraseWithAHungReadLetsTheNextSendIn(t *testing.T) {
	p := atDefaultTiming(t, "held-hung-erase", nil)
	answer := paneScreen(p, heldUntil(t, 0))
	var hung atomic.Bool
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		// The first read after the erase key hangs until its deadline.
		if b, _ := os.ReadFile(p.got); strings.Contains(string(b), keyErase) && hung.CompareAndSwap(false, true) {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(10 * time.Second):
			}
		}
		return answer(ctx, pane)
	}
	first := make(chan string, 1)
	go func() { first <- p.input(heldPrompt).Body.String() }()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(10 * time.Millisecond) {
		if b, _ := os.ReadFile(p.got); strings.Contains(string(b), keyEnter) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the first send never pressed Enter")
		}
	}
	if w := p.input("/help"); strings.Contains(w.Body.String(), "stop_in_progress") {
		t.Errorf("the next send = %d %s", w.Code, w.Body.String())
	}
	if body := <-first; !strings.Contains(body, "prompt_left_in_box") || !hung.Load() {
		t.Errorf("first send = %s (read hung: %v), want prompt_left_in_box", body, hung.Load())
	}
}

// A prompt of several lines is not taken out line by line: stopped half way, what is left would
// read as the whole instruction. It stays as typed and is reported as left, also when the lines
// read like a pasted item.
func TestHeldSubmitDoesNotEraseSeveralLines(t *testing.T) {
	for _, c := range []struct{ name, prompt, shown string }{
		{"plain", "reply with OK only\nand never delete anything", "reply with OK only\n  and never delete anything"},
		{"reads-like-an-item", "[Paste #1 - 16\nlines]", "[Paste #1 - 16\n  lines]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			before, held := startupFrame(t, "erased-after-refusal"), heldAs(t, c.shown)
			p := newHeldPane(t, "held-lines-"+c.name, func(keys string) string {
				if strings.Contains(keys, keyEnter) {
					return held
				}
				return before
			})
			endWatchOnAFurtherEnter()
			if err := typeLineAndSubmit(p.name, p.pane, c.prompt); !errors.Is(err, errSubmitLeft) {
				t.Errorf("err = %v, want the text reported as left", err)
			}
			if got := p.keys(); strings.Contains(got, keyErase) || !strings.Contains(got, keyEnter+keyEnter) {
				t.Errorf("keys = %q: want it entered again and nothing erased", got)
			}
		})
	}
}

// The retry's launch read is short, not the whole of what is left of the budget.
func TestHeldInitialPromptReadsTheLaunchBriefly(t *testing.T) {
	p := retried(t, "held-launch-read", secondAttemptTakes(t, startupFrame(t, "taken-after-refusal")), func(*heldPane) {})
	initialHeldBudget = time.Hour
	real := paneLaunch
	var longest time.Duration
	paneLaunch = func(ctx context.Context, tn string) (string, time.Time, bool) {
		if d, ok := ctx.Deadline(); ok {
			longest = max(longest, time.Until(d))
		}
		return real(ctx, tn)
	}
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if longest == 0 || longest > lockedRead {
		t.Errorf("launch read given %v, want at most %v", longest, lockedRead)
	}
}

// The retry's screen read runs on the context of the launch check before it, not on a timer of
// its own.
func TestHeldInitialPromptReadsTheScreenOnTheLaunchChecksContext(t *testing.T) {
	p := retried(t, "held-screen-read", secondAttemptTakes(t, startupFrame(t, "taken-after-refusal")), func(*heldPane) {})
	initialHeldBudget = time.Hour
	real, capture := paneLaunch, captureBootPane
	launchBy := map[time.Time]bool{}
	paneLaunch = func(ctx context.Context, tn string) (string, time.Time, bool) {
		if d, ok := ctx.Deadline(); ok {
			launchBy[d] = true
		}
		return real(ctx, tn)
	}
	shared := false
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		if d, ok := ctx.Deadline(); ok && launchBy[d] {
			shared = true
		}
		return capture(ctx, pane)
	}
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if !shared {
		t.Error("no screen read ran on a launch check's context")
	}
}

// failedAfterHold is the held frame once copilot's model load has failed under the hold: the
// composer still holds the prompt, and the sign-in is why.
func failedAfterHold(t *testing.T) string {
	t.Helper()
	held := startupFrame(t, "held")
	const refusal = " ! Managed account policy is still loading. Please wait a moment and try again."
	failed := strings.Replace(held, refusal, " ✗ Failed to load models: Error: no token", 1)
	if failed == held {
		t.Fatal("the frame has no refusal row")
	}
	return failed
}

// newModelLoadFailsPane is a held pane whose model load fails once the watch has entered the prompt
// again, and whose watch ends on that frame. Neither waits for the pane or a short window: behind a
// 600 ms window a stall of about that length left one Enter, and the failure was never shown.
func newModelLoadFailsPane(t *testing.T, name string) *heldPane {
	t.Helper()
	failed := failedAfterHold(t)
	p := newHeldPane(t, name, heldUntil(t, 0))
	// Neither is waited out: the failed frame ends the window, and an empty composer, which the
	// pane shows until it has read the first Enter, is never taken for a submit.
	submitCheckWindow, submitSettle = time.Minute, time.Minute
	keyTimeout = 10 * time.Second
	enteredAgain, shown := false, 0
	press := pressKeys
	pressKeys = func(pane string, d time.Duration, keys ...string) error {
		enteredAgain = true
		return press(pane, d, keys...)
	}
	held := captureBootPane
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		if !enteredAgain {
			return held(ctx, pane)
		}
		// The window stays open over the first of these reads, ten of submitCheckEvery and so past
		// heldEnterEvery: a key the watch wrongly pressed on the failed frame still reaches the pane.
		if shown++; shown >= 10 {
			submitCheckWindow = 0
		}
		return failed, nil
	}
	return p
}

// A model load that fails after a startup hold leaves the held text where it is, and says why: no
// key goes to a composer that a member may have added to since it was read, and a sender is still
// told not to send the text again.
func TestHeldSubmitThenModelLoadFailureKeepsTheTextAndSaysWhy(t *testing.T) {
	p := newModelLoadFailsPane(t, "held-then-failed")
	w := p.input(heldPrompt)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "prompt_left_in_box") ||
		!strings.Contains(w.Body.String(), "models") {
		t.Errorf("/input = %d %s, want 409 prompt_left_in_box naming the model load", w.Code, w.Body.String())
	}
	if got, want := p.keys(), heldPrompt+strings.Repeat(keyEnter, 2); got != want {
		t.Errorf("keys = %q, want %q: two Enters and no erase", got, want)
	}
}

// The launch prompt gets the same ending as a chat send: the held text stays, the reason stays
// prompt_left_in_box (a Console from before the detail existed must still tell a member to look in
// the terminal, not to send it again), and a detail names the model load for the Console that knows it.
func TestHeldInitialPromptThenModelLoadFailureNamesItInTheDetail(t *testing.T) {
	p := newModelLoadFailsPane(t, "held-launch-then-failed")
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	state, reason := initialState(t, p.name)
	if state != session.InitialPromptFailed || reason != "prompt_left_in_box" {
		t.Errorf("initial prompt = %q / %q, want failed / prompt_left_in_box", state, reason)
	}
	m, _ := session.ReadMeta(p.name)
	if m.InitialPromptDetail != session.InitialPromptDetailModelLoadFailed ||
		wireSession(m, false).InitialPromptDetail != session.InitialPromptDetailModelLoadFailed {
		t.Errorf("detail = %q, wire %q, want %q on both", m.InitialPromptDetail,
			wireSession(m, false).InitialPromptDetail, session.InitialPromptDetailModelLoadFailed)
	}
	if got, want := p.keys(), heldPrompt+strings.Repeat(keyEnter, 2); got != want {
		t.Errorf("keys = %q, want %q: two Enters and no erase", got, want)
	}
}

// The model load fails between the last watched frame and the erase's own look: the screen is no
// longer a held one, so no key goes to it.
func TestHeldEraseGivesNoKeyOnceTheModelLoadFailed(t *testing.T) {
	p := newHeldPane(t, "held-erase-failed", func(string) string { return failedAfterHold(t) })
	gate, ok := submitGate(session.KindCopilot)
	if !ok {
		t.Fatal("no gate")
	}
	erased, taken := eraseComposer(gate, p.pane, heldPrompt, heldPrompt, time.Now().Add(time.Second))
	if erased || taken {
		t.Errorf("eraseComposer = %v, %v, want it to leave the text", erased, taken)
	}
	if got := p.keys(); got != "" {
		t.Errorf("keys = %q, want none", got)
	}
}

// The retry's pane read ends with the launch checks' budget: a read that outlasts it types nothing,
// and the next attempt is made.
func TestHeldInitialPromptRetryReadOutlastingTheSharedBudgetTypesNothing(t *testing.T) {
	p := retried(t, "held-slow-read", secondAttemptTakes(t, startupFrame(t, "taken-after-refusal")), func(*heldPane) {})
	initialHeldBudget = time.Minute
	prevRead, realLaunch, capture := lockedRead, paneLaunch, captureBootPane
	t.Cleanup(func() { lockedRead = prevRead })
	lockedRead = 300 * time.Millisecond
	launchBy := map[time.Time]bool{}
	paneLaunch = func(ctx context.Context, tn string) (string, time.Time, bool) {
		if d, ok := ctx.Deadline(); ok {
			launchBy[d] = true
		}
		return realLaunch(ctx, tn)
	}
	// Only the first retry's read is slow, and it honours its context, as tmux's does.
	slow := 1
	var expired atomic.Int32
	captureBootPane = func(ctx context.Context, pane string) (string, error) {
		if d, ok := ctx.Deadline(); ok && launchBy[d] && slow > 0 {
			slow--
			select {
			case <-ctx.Done():
				expired.Add(1)
				return "", ctx.Err()
			case <-time.After(5 * time.Second):
			}
		}
		return capture(ctx, pane)
	}
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if expired.Load() != 1 {
		t.Errorf("%d reads ended with the budget, want 1", expired.Load())
	}
	if state, reason := initialState(t, p.name); state == session.InitialPromptFailed {
		t.Errorf("initial prompt = %q / %q, want it delivered by a later attempt", state, reason)
	}
	if got := strings.Count(p.keys(), heldPrompt); got != 2 {
		t.Errorf("typed %d times, want 2 (the slow read typed nothing)", got)
	}
}
