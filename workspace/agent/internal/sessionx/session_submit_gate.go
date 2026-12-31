package sessionx

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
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

// eraseBudget and eraseEvery bound eraseComposer, which runs under the terminal lock: it ends
// eraseBudget after the watch's window at the latest, short of the sendLockWait the next send
// gives it.
var (
	eraseBudget = 600 * time.Millisecond
	eraseEvery  = 50 * time.Millisecond
)

// enterObserve is how long after an Enter the pane is watched before what it shows is acted on:
// it draws what an Enter did up to half a second late. A further Enter goes only while that much
// of the watch's window is left. keyTimeout bounds one extra key press, which goes out under the
// terminal lock, and lockedRead each read of the launch nudge and the launch retry there.
var (
	enterObserve = 600 * time.Millisecond
	keyTimeout   = time.Second
	lockedRead   = time.Second
)

// paneLaunch reads which launch a pane belongs to. A test seam.
var paneLaunch = tmuxx.PaneLaunchContext

// minErase is the least time an erase is started with: its key press and a look after it.
const minErase = minKey + 100*time.Millisecond

// minKey is the least a key press is given when its caller's budget is nearly over.
const minKey = 200 * time.Millisecond

// pressKeys presses keys in pane within d; on an error whether they arrived is unknown. A test
// seam.
var pressKeys = func(pane string, d time.Duration, keys ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), min(keyTimeout, max(d, minKey)))
	defer cancel()
	return tmuxx.RunContext(ctx, append([]string{"send-keys", "-t", pane}, keys...)...)
}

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

// errSubmitLeftModelFailed is errSubmitLeft with the reason the held text stayed: the model load
// failed after the hold. It keeps the code, so every caller that tells a sender not to send the text
// again does so for this too.
var errSubmitLeftModelFailed = &sendRefused{status: http.StatusConflict, code: errSubmitLeft.code, gate: true,
	msg: errSubmitLeft.msg + "。Copilot がモデル一覧を取得できていません（サインインを確認してください） / " +
		"Copilot also cannot load its models, so check its sign-in"}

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

// eraseBy is when an erase of the prompt entered at entered has to be over.
func eraseBy(entered time.Time) time.Time {
	by, latest := time.Now().Add(eraseBudget), entered.Add(submitCheckWindow+eraseBudget)
	if latest.Before(by) {
		return latest
	}
	return by
}

// gatePaneBy is gatePane ending at by, however little is left.
func gatePaneBy(pane string, by time.Time) (string, bool) {
	ctx, cancel := context.WithDeadline(context.Background(), by)
	defer cancel()
	s, err := captureBootPane(ctx, pane)
	return s, err == nil && s != ""
}

// submitLook is what lookBeforeSubmit read off the pane for after the Enter.
type submitLook struct {
	doubtful bool // the sign-in may fail this submit
	emptyBox bool // the composer held nothing, so what is in it afterwards is this send's
	refused  bool // a startup refusal already stood on screen, so one seen later proves nothing
	// unattended is promptMarks.unattended, for the Enters the watch presses.
	unattended bool
	arrived    time.Time // promptMarks.arrived
}

// lookBeforeSubmit judges the pane right before a send types: err refuses it. startsTurn is
// promptMarks.startsTurn. An unreadable pane refuses nothing.
func lookBeforeSubmit(g agents.SubmitGate, pane string, startsTurn bool) (look submitLook, err error) {
	s, ok := gatePane(pane)
	if !ok {
		return submitLook{}, nil
	}
	if g.PromptStuck(s) || (g.SignedOut(s) && startsTurn) {
		return submitLook{}, gateRefusal(g)
	}
	draft, read := g.ComposerDraft(s)
	return submitLook{doubtful: g.SubmitDoubtful(s), emptyBox: read && draft == "", refused: g.Refused(s)}, nil
}

type submitResult int

const (
	submitWent      submitResult = iota // taken, or nothing on screen says it was not
	submitStuck                         // kept in the composer under a sign-in failure
	submitStuckHeld                     // held, then the model load failed: the text stays, the sign-in is why
	submitHeld                          // still held by a CLI that is starting up
	submitAbandoned                     // held, and a stop was asked for: no further Enter may go
	submitPaused                        // held, and the project was paused: no further Enter may go
	submitLeft                          // held once, and what the composer holds now cannot be told
)

// watchSubmit follows a prompt after its Enter, pressing Enter again while the CLI holds it. It
// answers as soon as a turn runs or the composer has settled empty, and also when the window ends
// without a refusal ever seen: text the CLI is merely keeping is not reported as lost. A further
// key needs the composer to have been empty before this send (look) and to show this send's text,
// unchanged since it was first seen held: draft is that text, for submitHeld and submitAbandoned.
// mark is stopMark from before the keys went in.
func watchSubmit(g agents.SubmitGate, name, pane, text string, look submitLook, mark uint64) (result submitResult, draft string) {
	return watchSubmitFrom(g, name, pane, text, look, mark, "")
}

// watchSubmitFrom is watchSubmit for an Enter that was just pressed on a composer already seen
// holding held, this send's text: the watch starts from that sight, so that a screen that cannot
// be read, a dialog or a composer emptied by hand afterwards is reported as left, never as taken.
func watchSubmitFrom(g agents.SubmitGate, name, pane, text string, look submitLook, mark uint64, held string) (result submitResult, draft string) {
	start := time.Now()
	entered := start
	refused := false
	// A held screen was passed over as too early to judge: the window may not end in "taken"
	// for want of anything newer.
	passedOver := false
	for {
		time.Sleep(submitCheckEvery)
		// Measured from before the read, not after it: a slow read hands back the screen of
		// when it was asked. Until the latest Enter is old enough to have been drawn, nothing is
		// concluded from a prompt still shown as held.
		asked := time.Now()
		s, ok := gatePaneWithin(pane, submitCheckWindow-time.Since(start))
		observed := asked.Sub(entered) >= enterObserve
		last := time.Since(start) >= submitCheckWindow && observed
		now, read := "", false
		if ok {
			if g.TurnRunning(s) {
				return submitWent, ""
			}
			now, read = g.ComposerDraft(s)
			switch {
			case g.SubmitHeld(s):
				if held == "" {
					if !look.emptyBox || !g.OwnDraft(text, now) {
						// Before the Enter can have been drawn this may be the screen from
						// before it: a draft under a standing refusal reads as held already.
						if !observed {
							passedOver = true
							break
						}
						return submitLeft, ""
					}
					held = now
				}
				switch {
				case now != held: // somebody is typing over it
					return submitLeft, ""
				case stopAsked(name, mark):
					if observed {
						return submitAbandoned, held
					}
				case last:
					return submitHeld, held
				case asked.Sub(entered) >= heldEnterEvery && submitCheckWindow-time.Since(start) >= enterObserve:
					if err := pressUnlessPausedFor(name, look.unattended, look.arrived, func() error { return pressKeys(pane, keyTimeout, "Enter") }); err != nil {
						var paused *sendRefused
						if errors.As(err, &paused) {
							return submitPaused, held
						}
						return submitLeft, ""
					}
					entered = time.Now()
				}
			case read && now == "" && asked.Sub(start) >= submitSettle && !(g.Refused(s) && (held != "" || !look.refused)):
				return submitWent, ""
			}
			// A refusal that was not there before the keys went in answers this send, whether or
			// not its text has been seen under it.
			refused = refused || !look.refused && g.Refused(s)
		}
		if last {
			switch {
			// A model load that failed after a startup hold: the composer still shows the held
			// text and the screen now says the sign-in is why it stays. No key goes to it: whether a
			// member added to it since the last read cannot be told apart from the read.
			case held != "" && ok && read && now == held && g.PromptStuck(s):
				return submitStuckHeld, ""
			// Once refused, only a composer read empty with a turn after the refusal (or the
			// refusal gone) says it went.
			case (held != "" || refused || passedOver) && (!read || now != "" || g.Refused(s)):
				return submitLeft, ""
			case held == "" && ok && look.doubtful && g.PromptStuck(s):
				return submitStuck, ""
			}
			return submitWent, ""
		}
	}
}

// eraseComposer deletes held, this send's text, and reports whether it is gone unsubmitted: an
// empty composer under a refusal no turn has followed. It presses once, only when that one press
// takes all of held and the composer still shows it, and only with time for it before by: a
// draft typed over it, a dialog or an unreadable screen gets no key, and no part of a prompt is
// ever left behind. taken reports a turn running, so the prompt went after all.
func eraseComposer(g agents.SubmitGate, pane, text, held string, by time.Time) (erased, taken bool) {
	return eraseDraft(g, pane, text, held, by, true)
}

// eraseUnsent is eraseComposer for text no Enter has followed: the send was stopped between its
// paste and its Enter. There is no refusal to look for, so an empty composer is what erased
// means, and what the composer holds has to be this send's text as the CLI shows it (held is read
// off the screen, not given). A turn running on screen is somebody else's here and gets no key.
func eraseUnsent(g agents.SubmitGate, pane, text string, by time.Time) bool {
	erased, _ := eraseDraft(g, pane, text, "", by, false)
	return erased
}

// eraseDraft is the press-once erase of eraseComposer and eraseUnsent. entered says an Enter
// followed the text; held is then the draft the watch saw, and otherwise it is read off the first
// screen and has to be text's own.
func eraseDraft(g agents.SubmitGate, pane, text, held string, by time.Time, entered bool) (erased, taken bool) {
	// A prompt no single press erases costs no screen read.
	if entered && g.EraseKeys(text, held) == nil || time.Until(by) < minErase {
		return false, false
	}
	s, ok := gatePaneBy(pane, by)
	if !ok {
		return false, false
	}
	if g.TurnRunning(s) {
		return false, entered
	}
	draft, read := g.ComposerDraft(s)
	if !entered {
		if !read || !g.OwnDraft(text, draft) {
			return false, false
		}
		held = draft
	}
	keys := g.EraseKeys(text, held)
	if keys == nil || entered && !g.SubmitHeld(s) || draft != held || time.Until(by) < minKey {
		return false, false
	}
	if pressKeys(pane, time.Until(by), keys...) != nil {
		return false, false
	}
	for time.Now().Before(by) {
		time.Sleep(eraseEvery)
		s, ok := gatePaneBy(pane, by)
		if !ok {
			return false, false
		}
		if g.TurnRunning(s) {
			return false, entered
		}
		draft, read := g.ComposerDraft(s)
		switch {
		case !read:
			return false, false
		case draft == "":
			return !entered || g.Refused(s), false
		case draft != held:
			return false, false
		}
	}
	return false, false
}

// nudgeDraft is a launch prompt's second Enter for a kind with a submit gate: pressed only while
// the composer of the same launch still shows the prompt, so that it reaches no dialog, no turn
// and nobody else's text, and under the terminal lock. taken (nil for a kind whose source cannot
// tell) reports that the kind's own source already holds this very prompt: a composer that shows
// the same text again is then somebody's later paste, not the prompt the Enter swallowed. It is
// asked last, after the screen, and only a positive answer holds the Enter back: when in doubt the
// nudge is pressed, as it always was.
// The error tells of a pause that came first: the prompt was not submitted.
func nudgeDraft(g agents.SubmitGate, name, pane, text, launch string, mark uint64, taken func() bool) error {
	unlock, err := lockSend(name)
	if err != nil {
		return nil
	}
	defer unlock()
	defer holdBox(name)()
	ctx, cancel := context.WithTimeout(context.Background(), lockedRead)
	defer cancel()
	if id, _, ok := paneLaunch(ctx, session.TmuxName(name)); !ok || id != launch {
		return nil
	}
	s, ok := gatePaneWithin(pane, lockedRead)
	if !ok || g.TurnRunning(s) || g.SubmitHeld(s) || stopAsked(name, mark) {
		return nil
	}
	if draft, read := g.ComposerDraft(s); read && g.OwnDraft(text, draft) && (taken == nil || !taken()) {
		err := pressUnlessPaused(name, func() error { return pressKeys(pane, keyTimeout, "Enter") })
		var paused *sendRefused
		if errors.As(err, &paused) {
			return unsubmitted(g, name, pane, text, time.Now(), submitPaused, draft)
		}
	}
	return nil
}
