package sessionx

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// typedFrame is copilot with heldPrompt typed into an idle composer and no Enter pressed: the
// held frame without the startup notice that the Enter would have drawn.
func typedFrame(t *testing.T) string {
	t.Helper()
	var keep []string
	for _, l := range strings.Split(startupFrame(t, "held"), "\n") {
		if !strings.Contains(l, "Managed account policy") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// stopInThePause has a stop asked inside the wait between the text and the Enter.
func stopInThePause(t *testing.T, name string) {
	t.Helper()
	prev := submitPause
	t.Cleanup(func() { submitPause = prev })
	// After the real wait: the pane has read the text by then, also on a loaded host.
	submitPause = func(d time.Duration) { prev(d); noteStopAsked(name) }
}

// A stop asked between the paste and the Enter keeps the Enter back and takes the text out again.
func TestStopBeforeEnterKeepsTheEnterBackAndErases(t *testing.T) {
	typed, empty := typedFrame(t), startupFrame(t, "erased-after-refusal")
	p := newHeldPane(t, "stop-before-enter", func(keys string) string {
		if strings.Contains(keys, heldPrompt) && !strings.Contains(keys, keyErase) {
			return typed
		}
		return empty
	})
	stopInThePause(t, p.name)
	err := typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if !errors.Is(err, errSubmitStopped) || !errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want send_stopped with nothing submitted", err)
	}
	if got, want := p.keys(), heldPrompt+keyErase; got != want {
		t.Errorf("keys = %q, want the text and its erase, no Enter (%q)", got, want)
	}
}

// Text that was in the composer before this send is not this send's to erase.
func TestStopBeforeEnterKeepsADraftThatWasThere(t *testing.T) {
	typed := typedFrame(t)
	p := newHeldPane(t, "stop-before-enter-draft", func(string) string { return typed })
	stopInThePause(t, p.name)
	err := typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if !errors.Is(err, errSubmitLeft) || errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want the text reported as left in the composer", err)
	}
	if got := p.keys(); got != heldPrompt {
		t.Errorf("keys = %q, want the text alone: no Enter and no erase", got)
	}
}

// An erase that does not empty the composer is reported as left, and still presses no Enter.
func TestStopBeforeEnterReportsATextThatStays(t *testing.T) {
	typed, empty := typedFrame(t), startupFrame(t, "erased-after-refusal")
	p := newHeldPane(t, "stop-before-enter-stays", func(keys string) string {
		if strings.Contains(keys, heldPrompt) {
			return typed
		}
		return empty
	})
	eraseBudget = 450 * time.Millisecond // above minErase, or no key is tried at all
	stopInThePause(t, p.name)
	err := typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if !errors.Is(err, errSubmitLeft) || errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want the text reported as left in the composer", err)
	}
	if got, want := p.keys(), heldPrompt+keyErase; got != want {
		t.Errorf("keys = %q, want the text and one erase that did not take, no Enter (%q)", got, want)
	}
}

// A launch prompt is dropped by a stop asked before its Enter, and nothing submits it later.
func TestStopBeforeEnterDropsTheInitialPrompt(t *testing.T) {
	typed, empty := typedFrame(t), startupFrame(t, "erased-after-refusal")
	p := newHeldPane(t, "stop-before-enter-initial", func(keys string) string {
		if strings.Contains(keys, heldPrompt) && !strings.Contains(keys, keyErase) {
			return typed
		}
		return empty
	})
	submitCheckWindow, initialHeldPause, initialHeldBudget = 100*time.Millisecond, 10*time.Millisecond, time.Minute
	stopInThePause(t, p.name)
	deliverInitialPrompt(p.name, heldPrompt, raiseInitialPrompt(p.name))
	if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "send_stopped" {
		t.Errorf("initial prompt = %q / %q, want failed / send_stopped", state, reason)
	}
	if got := p.keys(); strings.Contains(got, keyEnter) {
		t.Errorf("keys = %q: an Enter went after the stop", got)
	}
}

const (
	linesPrompt = "reply with OK only\nand never delete anything"
	linesShown  = "reply with OK only\n  and never delete anything"
	linesTail   = "and never delete anything"
)

// entersAfterText counts the Enters the pane read after the last line of linesPrompt.
func entersAfterText(keys string) int {
	i := strings.LastIndex(keys, linesTail)
	if i < 0 {
		return 0
	}
	return strings.Count(keys[i:], keyEnter)
}

// linesHeldUntil is copilot holding a prompt of several lines (which no key erases) until the
// Enter numbered taken, when it runs it. Before the first Enter the composer is empty. swapped,
// when it reads true, is somebody else's text in the composer.
func linesHeldUntil(t *testing.T, taken int, swapped func() bool) func(string) string {
	empty, held := startupFrame(t, "erased-after-refusal"), heldAs(t, linesShown)
	running := startupFrame(t, "taken-after-refusal")
	other := heldAs(t, "my own words")
	return func(keys string) string {
		switch n := entersAfterText(keys); {
		case n >= taken:
			return running
		case n == 0:
			return empty
		case swapped != nil && swapped():
			return other
		default:
			return held
		}
	}
}

// A launch prompt of several lines that the CLI keeps past the watch is entered again, by the
// retry, instead of being left in the box: it is typed once, nothing is erased, and the Enter
// that finally takes it comes from the retry.
func TestHeldInitialPromptOfSeveralLinesIsEnteredAgain(t *testing.T) {
	p := retried(t, "lines-initial", linesHeldUntil(t, 6, nil), func(*heldPane) {})
	// Each watch enters the prompt at most once more, so the 6th Enter is the retry's however fast
	// the host is. A slow one needs more than retried's budget to get there, and the budget is not
	// what this test is about.
	endWatchOnAFurtherEnter()
	initialHeldBudget = time.Minute
	deliverInitialPrompt(p.name, linesPrompt, raiseInitialPrompt(p.name))
	if state, reason := initialState(t, p.name); state == session.InitialPromptFailed {
		t.Errorf("initial prompt = %q / %q, want it delivered", state, reason)
	}
	got := p.keys()
	if strings.Count(got, linesTail) != 1 || strings.Contains(got, keyErase) {
		t.Errorf("keys = %q: want the text typed once and nothing erased", got)
	}
	if n := entersAfterText(got); n < 6 {
		t.Errorf("%d Enters, want the retry to press until the 6th takes it", n)
	}
}

// What the composer holds when the retry looks is somebody else's: no key goes, and the prompt is
// reported as left.
func TestHeldInitialPromptOfSeveralLinesLeavesAReplacedDraftAlone(t *testing.T) {
	var swapped atomic.Bool
	p := retried(t, "lines-initial-swapped", linesHeldUntil(t, 100, swapped.Load), func(*heldPane) { swapped.Store(true) })
	submitCheckWindow, heldEnterEvery = 400*time.Millisecond, 100*time.Millisecond
	deliverInitialPrompt(p.name, linesPrompt, raiseInitialPrompt(p.name))
	if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "prompt_left_in_box" {
		t.Errorf("initial prompt = %q / %q, want failed / prompt_left_in_box", state, reason)
	}
	got := p.keys()
	if n := entersAfterText(got); n < 1 || n > 5 {
		t.Errorf("%d Enters, want only the first attempt's", n)
	}
	if strings.Contains(got, "my own words") {
		t.Errorf("keys = %q: somebody else's text was typed over", got)
	}
}

// A stop that arrives while the retry waits ends it with no further Enter.
func TestHeldInitialPromptOfSeveralLinesIsDroppedByAStop(t *testing.T) {
	var after atomic.Int32
	p := retried(t, "lines-initial-stop", linesHeldUntil(t, 100, nil), func(p *heldPane) {
		after.Store(int32(entersAfterText(p.keys())))
		noteStop(p.name)
	})
	submitCheckWindow, heldEnterEvery = 400*time.Millisecond, 100*time.Millisecond
	deliverInitialPrompt(p.name, linesPrompt, raiseInitialPrompt(p.name))
	if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "prompt_left_in_box" {
		t.Errorf("initial prompt = %q / %q, want failed / prompt_left_in_box", state, reason)
	}
	if n := entersAfterText(p.keys()); n != int(after.Load()) {
		t.Errorf("%d Enters after the stop, want the %d before it", n, after.Load())
	}
}

// Held for good, the prompt is retried only for the budget and then reported as left in the box.
func TestHeldInitialPromptOfSeveralLinesGivesUpWithItsText(t *testing.T) {
	p := retried(t, "lines-initial-out", linesHeldUntil(t, 1000, nil), func(*heldPane) {})
	initialHeldBudget = 600 * time.Millisecond
	submitCheckWindow, heldEnterEvery = 400*time.Millisecond, 100*time.Millisecond
	deliverInitialPrompt(p.name, linesPrompt, raiseInitialPrompt(p.name))
	if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "prompt_left_in_box" {
		t.Errorf("initial prompt = %q / %q, want failed / prompt_left_in_box", state, reason)
	}
	if got := p.keys(); strings.Count(got, linesTail) != 1 || strings.Contains(got, keyErase) {
		t.Errorf("keys = %q: want the text typed once and nothing erased", got)
	}
}

// Several lines cannot be erased by one key: a stop before the Enter leaves them, and presses
// nothing.
func TestStopBeforeEnterLeavesSeveralLinesAlone(t *testing.T) {
	empty, shown := startupFrame(t, "erased-after-refusal"), typedAs(t, linesShown)
	p := newHeldPane(t, "stop-before-enter-lines", func(keys string) string {
		if strings.Contains(keys, linesTail) {
			return shown
		}
		return empty
	})
	stopInThePause(t, p.name)
	err := typeLineAndSubmit(p.name, p.pane, linesPrompt)
	if !errors.Is(err, errSubmitLeft) || errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want the text reported as left in the composer", err)
	}
	// The line break inside the text reads as a carriage return on the pane; nothing follows it.
	if got, want := p.keys(), strings.ReplaceAll(linesPrompt, "\n", keyEnter); got != want {
		t.Errorf("keys = %q, want the text alone (%q)", got, want)
	}
}

// A turn on screen is somebody else's: no key goes to a composer under it.
func TestStopBeforeEnterPressesNothingUnderARunningTurn(t *testing.T) {
	empty, running := startupFrame(t, "erased-after-refusal"), startupFrame(t, "taken-after-refusal")
	p := newHeldPane(t, "stop-before-enter-turn", func(keys string) string {
		if strings.Contains(keys, heldPrompt) {
			return running
		}
		return empty
	})
	stopInThePause(t, p.name)
	err := typeLineAndSubmit(p.name, p.pane, heldPrompt)
	if !errors.Is(err, errSubmitLeft) || errors.Is(err, errPromptNotTyped) {
		t.Errorf("err = %v, want the text reported as left in the composer", err)
	}
	if got := p.keys(); got != heldPrompt {
		t.Errorf("keys = %q, want the text alone", got)
	}
}

// typedAs is typedFrame with draft in the composer.
func typedAs(t *testing.T, draft string) string {
	t.Helper()
	typed := typedFrame(t)
	out := strings.Replace(typed, "❯ "+heldPrompt, "❯ "+draft, 1)
	if out == typed {
		t.Fatal("the frame does not hold the prompt")
	}
	return out
}

// A changed pane ends the retry without pressing Enter. A model-load failure explains why
// the prompt stayed only when the pane still shows the same draft.
func TestHeldInitialPromptOfSeveralLinesEndsAsLeftWhenThePaneChanged(t *testing.T) {
	failed := strings.Replace(failedAfterHold(t), "❯ "+heldPrompt, "❯ "+linesShown, 1)
	for _, c := range []struct {
		name, screen, detail string
	}{
		{"emptied-by-hand", startupFrame(t, "erased-after-refusal"), ""},
		{"model-load-failed", failed, session.InitialPromptDetailModelLoadFailed},
		{"model-load-failed-with-replaced-draft", strings.Replace(failed, linesShown, "my own words", 1), ""},
		{"unreadable", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			held := linesHeldUntil(t, 1000, nil)
			retry := false
			p := retried(t, "lines-retry-"+c.name, func(keys string) string {
				if retry {
					return c.screen
				}
				return held(keys)
			}, func(*heldPane) { retry = true })
			submitCheckWindow, submitSettle = 400*time.Millisecond, 100*time.Millisecond
			heldEnterEvery = time.Hour
			deliverInitialPrompt(p.name, linesPrompt, raiseInitialPrompt(p.name))
			if !retry {
				t.Error("the launch prompt never reached its retry wait")
			}
			if state, reason := initialState(t, p.name); state != session.InitialPromptFailed || reason != "prompt_left_in_box" {
				t.Errorf("initial prompt = %q / %q, want failed / prompt_left_in_box", state, reason)
			}
			m, _ := session.ReadMeta(p.name)
			if m.InitialPromptDetail != c.detail {
				t.Errorf("initial prompt detail = %q, want %q", m.InitialPromptDetail, c.detail)
			}
			if got := p.keys(); entersAfterText(got) != 1 || strings.Count(got, linesTail) != 1 || strings.Contains(got, keyErase) {
				t.Errorf("keys = %q, want the original text and Enter only", got)
			}
		})
	}
}

// The retry presses nothing when the pane now belongs to another launch.
func TestHeldInitialPromptOfSeveralLinesIsNotEnteredIntoAnotherLaunch(t *testing.T) {
	var moved atomic.Bool
	p := retried(t, "lines-relaunch", linesHeldUntil(t, 1000, nil), func(*heldPane) { moved.Store(true) })
	submitCheckWindow, heldEnterEvery = 400*time.Millisecond, 100*time.Millisecond
	real := paneLaunch
	var calls atomic.Int32
	paneLaunch = func(ctx context.Context, tn string) (string, time.Time, bool) {
		id, at, ok := real(ctx, tn)
		if moved.Load() && calls.Add(1) > 0 {
			id += "-next"
		}
		return id, at, ok
	}
	deliverInitialPrompt(p.name, linesPrompt, raiseInitialPrompt(p.name))
	if state, _ := initialState(t, p.name); state != session.InitialPromptFailed {
		t.Errorf("initial prompt = %q, want failed", state)
	}
	if n := entersAfterText(p.keys()); n > 5 {
		t.Errorf("%d Enters, want only the first attempt's", n)
	}
}

// The retry's watch starts from the held draft it just read: whatever the screen shows after its
// Enter, a composer emptied by hand under the refusal, a failed model load and a screen that
// cannot be read are each left or stuck, never a prompt that went.
func TestWatchSubmitFromAHeldDraftNeverReportsItSent(t *testing.T) {
	empty := startupFrame(t, "erased-after-refusal")
	failed := strings.Replace(heldAs(t, linesShown), " ! Managed account policy is still loading. Please wait a moment and try again.",
		" ✗ Failed to load models: Error: no token", 1)
	for _, c := range []struct {
		name, screen string
		want         submitResult
	}{
		{"emptied-by-hand", empty, submitLeft},
		{"model-load-failed", failed, submitStuckHeld},
		{"unreadable", "", submitLeft},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newHeldPane(t, "watch-from-"+c.name, func(string) string { return c.screen })
			submitCheckWindow, submitSettle = 600*time.Millisecond, 100*time.Millisecond
			gate, _ := submitGate(session.KindCopilot)
			look := submitLook{emptyBox: true, refused: true}
			draft := "reply with OK only\n  and never delete anything"
			if got, _ := watchSubmitFrom(gate, p.name, p.pane, linesPrompt, look, stopMark(p.name), draft); got != c.want {
				t.Errorf("result = %v, want %v", got, c.want)
			}
		})
	}
}
