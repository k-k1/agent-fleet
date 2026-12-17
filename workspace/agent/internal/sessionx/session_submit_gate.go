package sessionx

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The sessionx half of agents.SubmitGate: a send to a CLI that cannot run it is refused instead
// of answered 200. typeLineAndSubmitGuarded asks it, so /input, /turn, the launch prompt and the
// server-side injections all do.

var (
	// submitCheckWindow is how long a submit is watched before what is still in the composer
	// counts as not submitted. The terminal lock is held meanwhile, so with the submit delay it
	// has to stay under sendLockWait, or a second send is refused as if a stop were running.
	// Variables so tests can shorten them.
	submitCheckWindow = 2 * time.Second
	submitCheckEvery  = 200 * time.Millisecond
	// submitSettle is how long an empty composer is not yet taken as a submit: a starting CLI
	// draws the typed text after the Enter (agents/copilot/startup.go).
	submitSettle = time.Second
	// heldEnterEvery spaces the further Enters for a prompt the CLI is holding.
	heldEnterEvery = 700 * time.Millisecond
	// A launch prompt has nobody to send it again, so it is typed again this often and this long
	// while the CLI keeps holding it.
	initialHeldPause  = 2 * time.Second
	initialHeldBudget = time.Minute
)

// eraseBudget and eraseEvery bound eraseComposer, which runs under the terminal lock; one round
// deletes one line.
var (
	eraseBudget = 600 * time.Millisecond
	eraseEvery  = 50 * time.Millisecond
)

// minLook is the least a pane read of the watch is given, its window over or not.
const minLook = 500 * time.Millisecond

// How a send ends whose prompt the CLI did not take. errSubmitHeld and errSubmitStopped mean the
// text was taken out of the composer again, so sending it anew cannot run it twice;
// errSubmitLeft means it is, or may be, still there.
var (
	errSubmitHeld = &sendRefused{status: http.StatusConflict, code: "session_starting",
		msg: errStillBooting.msg, gate: true}
	errSubmitStopped = &sendRefused{status: http.StatusConflict, code: "send_stopped",
		msg: "送信を待っている間に停止されたため、送信していません / " +
			"the session was stopped while this message was waiting, so it was not sent", gate: true}
	errSubmitLeft = &sendRefused{status: http.StatusConflict, code: "prompt_left_in_box",
		msg: "CLI が送信を受け付けず、文面が端末の入力欄に残っている可能性があります。端末で確認して、送信するか消してください / " +
			"the CLI did not take the prompt and it may still be in the terminal's input box; " +
			"submit or clear it there", gate: true}
)

func submitGate(kind string) (agents.SubmitGate, bool) {
	a, _ := RegisteredAgent(kind)
	g, ok := a.(agents.SubmitGate)
	return g, ok
}

func gateRefusal(g agents.SubmitGate) *sendRefused {
	code, msg := g.SubmitRefusal()
	return &sendRefused{status: http.StatusConflict, code: code, msg: msg, gate: true}
}

// isGateRefusal reports a send refused by a kind's agents.SubmitGate.
func isGateRefusal(err error) bool {
	var r *sendRefused
	return errors.As(err, &r) && r.gate
}

// gatePane reads the pane for a gate; false when it could not be read.
func gatePane(pane string) (string, bool) { return gatePaneWithin(pane, finalLookTimeout) }

// gatePaneWithin is gatePane given at most d, but never less than minLook.
func gatePaneWithin(pane string, d time.Duration) (string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), min(finalLookTimeout, max(d, minLook)))
	defer cancel()
	s, err := captureBootPane(ctx, pane)
	return s, err == nil && s != ""
}

// submitLook is what lookBeforeSubmit read off the pane for after the Enter.
type submitLook struct {
	doubtful bool // the sign-in may fail this submit
	emptyBox bool // the composer held nothing, so what is in it afterwards is this send's
}

// lookBeforeSubmit judges the pane right before text is typed: err refuses it. An unreadable pane
// refuses nothing.
func lookBeforeSubmit(g agents.SubmitGate, pane, text string) (look submitLook, err error) {
	s, ok := gatePane(pane)
	if !ok {
		return submitLook{}, nil
	}
	slash := slashCmdRe.MatchString(strings.TrimSpace(text))
	if g.PromptStuck(s) || (g.SignedOut(s) && !slash) {
		return submitLook{}, gateRefusal(g)
	}
	draft, read := g.ComposerDraft(s)
	return submitLook{doubtful: g.SubmitDoubtful(s), emptyBox: read && draft == ""}, nil
}

type submitResult int

const (
	submitWent      submitResult = iota // taken, or nothing on screen says it was not
	submitStuck                         // kept in the composer under a sign-in failure
	submitHeld                          // still held by a CLI that is starting up
	submitAbandoned                     // held, and a stop was asked for: no further Enter may go
	submitLeft                          // held once, and what the composer holds now cannot be told
)

// watchSubmit follows a prompt after its Enter, pressing Enter again while the CLI holds it. It
// answers as soon as a turn runs or the composer has settled empty, and also when the window ends
// without a refusal ever seen: text the CLI is merely keeping is not reported as lost. Once a
// refusal was seen, only the draft first seen under it is entered again or (draft, for submitHeld
// and submitAbandoned) offered for erasing. mark is stopMark from before the keys went in.
func watchSubmit(g agents.SubmitGate, name, pane string, doubtful bool, mark uint64) (result submitResult, draft string) {
	start := time.Now()
	entered := start
	held := ""
	for {
		time.Sleep(submitCheckEvery)
		last := time.Since(start) >= submitCheckWindow
		s, ok := gatePaneWithin(pane, submitCheckWindow-time.Since(start))
		now, read := "", false
		if ok {
			if g.TurnRunning(s) {
				return submitWent, ""
			}
			now, read = g.ComposerDraft(s)
			switch {
			case g.SubmitHeld(s):
				if held == "" {
					held = now
				}
				switch {
				case now != held: // somebody is typing over it
					return submitLeft, ""
				case stopAsked(name, mark):
					return submitAbandoned, held
				case last:
					return submitHeld, held
				case time.Since(entered) >= heldEnterEvery:
					// A failed key press shows as a prompt still held at the next look.
					_ = tmuxx.Run("send-keys", "-t", pane, "Enter")
					entered = time.Now()
				}
			case read && now == "" && time.Since(start) >= submitSettle:
				return submitWent, ""
			}
		}
		if last {
			switch {
			case held != "" && (!read || now != ""):
				return submitLeft, ""
			case held == "" && ok && doubtful && g.PromptStuck(s):
				return submitStuck, ""
			}
			return submitWent, ""
		}
	}
}

// eraseComposer deletes held, this send's text, which the caller has just read in the composer,
// and reports whether it reads empty. Every further key needs the composer to show what is left of
// held: a draft typed over it, a dialog or an unreadable screen gets none. taken reports a turn
// that started meanwhile, so the prompt went after all.
func eraseComposer(g agents.SubmitGate, pane, held string) (erased, taken bool) {
	args := append([]string{"send-keys", "-t", pane}, g.EraseKeys()...)
	squash := func(s string) string { return strings.Join(strings.Fields(s), "") }
	want := squash(held)
	for deadline := time.Now().Add(eraseBudget); time.Now().Before(deadline); {
		if tmuxx.Run(args...) != nil {
			return false, false
		}
		time.Sleep(eraseEvery)
		s, ok := gatePaneWithin(pane, time.Until(deadline))
		if !ok {
			return false, false
		}
		if g.TurnRunning(s) {
			return false, true
		}
		draft, read := g.ComposerDraft(s)
		if !read || !strings.HasPrefix(want, squash(draft)) {
			return false, false
		}
		if draft == "" {
			return true, false
		}
	}
	return false, false
}

// nudgeDraft is a launch prompt's second Enter for a kind with a submit gate: pressed only while
// the composer still shows a draft, so that it reaches no dialog and no turn, and under the
// terminal lock, so that it submits nobody's text half typed.
func nudgeDraft(g agents.SubmitGate, name, pane string, mark uint64) {
	unlock, err := lockSend(name)
	if err != nil {
		return
	}
	defer unlock()
	s, ok := gatePane(pane)
	if !ok || g.TurnRunning(s) || g.SubmitHeld(s) || stopAsked(name, mark) {
		return
	}
	if draft, read := g.ComposerDraft(s); read && draft != "" {
		_ = tmuxx.Run("send-keys", "-t", pane, "Enter")
	}
}
