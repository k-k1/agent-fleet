package sessionx

// The "stop after this turn" arm (docs/log/85): a session folds itself away once the turn it
// is running ends, so an unattended run does not sit there holding the workspace awake.
//
// Three things are deliberately separate here.
//
//   - ARMING is what the user reaches: the MCP tool af_stop_after_turn when they said it in
//     prose to the session, this handler when they pressed it in the Console. Both write the
//     same instant into the meta and nothing else.
//   - DECIDING that the turn ended is not done here at all. The report reconciler
//     (chatx/chat_report_reconcile.go) already reads that level — end-of-turn marker, pending
//     question / plan / permission, subagent, transcript growth, pane spinner, interruptions
//     held by auto-resume — and a second detector next to it would answer differently the
//     first time either one changed (the shape of the docs/log/75 busy-state drift).
//   - STOPPING is haltSessionMeta, the same path the Console's halt button takes, so the
//     carry-over promotion and the graceful-stop ordering cannot be missed here.
//
// Never stop inside the tool call itself. The call runs INSIDE the turn: killing the pane
// there loses the answer that is still being written, the tool result never returns, and the
// resume that follows costs a whole turn (docs/log/75 §75.10). The arm is the answer to that
// — it makes the stop happen after the end of the turn instead of instead of it.

import (
	"crypto/rand"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// stopArmVisible is the arm as the wire shows it: empty once it has expired, so a row can
// never claim a session is about to stop when nothing will act on it any more. The same
// treatment the keep-awake pin gets on the render side.
func stopArmVisible(m session.Meta) string {
	if _, live := session.StopArmedAt(m, time.Now()); !live {
		return ""
	}
	return m.StopAfterTurnAt
}

// HandleSessionStopAfterTurn (POST /sessions/{name}/stop-after-turn {"on":true|false}) arms
// or releases the one-shot self-stop. Arming again while armed re-stamps the instant, which
// is also how the expiry is extended.
func HandleSessionStopAfterTurn(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var req struct {
		On bool `json:"on"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	var m session.Meta
	ok := false
	if run := scheduledRunAt(r); run.IsZero() || !req.On {
		m, ok = setStopArm(name, req.On)
	} else if err := pressUnlessPausedFor(name, true, run, func() (err error) {
		m, ok, err = setRunStopArm(name, run)
		return err
	}); err != nil {
		writeAnswerRefusal(w, err)
		return
	}
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"name": name, "stopAfterTurnAt": stopArmVisible(m)})
}

// setStopArm writes (on) or drops (off) the arm. It takes the same mutex as the deletion lock
// and the keep-awake pin: GET /sessions writes StoppedAt back as a side effect, and without
// serializing, a list that started before this call would put the old meta back and the arm
// would vanish with no error anywhere.
func setStopArm(name string, on bool) (session.Meta, bool) {
	m, ok := UpdateSessionMeta(name, func(m *session.Meta) bool { applyStopArm(m, on); return true })
	if !ok {
		return session.Meta{}, false
	}
	return m, true
}

func applyStopArm(m *session.Meta, on bool) {
	if on {
		m.StopAfterTurnAt, m.StopArmID = time.Now().Format(time.RFC3339), rand.Text()
	} else {
		m.StopAfterTurnAt, m.StopArmID = "", ""
	}
	// Whatever the user does to the arm now is theirs: the budget no longer owns it, and an
	// arm it had displaced is superseded.
	m.SpendCapArmAt, m.SpendCapArmPrev = "", ""
	m.StopRunArmAt, m.StopRunAt = "", ""
}

func init() {
	session.RunStopStands = func(name, run string) bool {
		at, err := time.Parse(time.RFC3339Nano, run)
		return err == nil && agents.LastPromptOfRun(name, at)
	}
}

// setRunStopArm is setStopArm for the stop that belongs to the turn of a scheduled run. The look here
// spares the arm of a newer prompt; what comes later is seen by whoever reads the arm (RunStopStands).
func setRunStopArm(name string, run arrival) (session.Meta, bool, error) {
	superseded := false
	m, ok := UpdateSessionMeta(name, func(m *session.Meta) bool {
		if superseded = m.Archived || !agents.LastPromptOfRun(name, run.Time); superseded {
			return false
		}
		now := time.Now()
		_, live := session.StopArmedAt(*m, now)
		if held := m.StopAfterTurnAt; live && m.StopRunArmAt != held {
			// The budget's stop or the member's is kept, as it outlasts the run; the member's can stand for
			// the budget's too (armForCrossing). Behind the budget's, this one comes back if the cap is raised.
			if at := now.Format(time.RFC3339); session.SpendCapOwnsArm(*m) && at != held {
				m.SpendCapArmPrev, m.StopRunArmAt, m.StopRunAt = at, at, run.Format(time.RFC3339Nano)
			}
			return true
		}
		applyStopArm(m, true)
		m.StopRunArmAt, m.StopRunAt = m.StopAfterTurnAt, run.Format(time.RFC3339Nano)
		return true
	})
	if superseded {
		return session.Meta{}, false, &sendRefused{status: http.StatusConflict, code: "run_superseded",
			msg: "that run's prompt is not the last one the session was given, or the session was stopped since, so its stop was not armed"}
	}
	return m, ok, nil
}

// clearStopArm drops the arm from the meta on disk and returns the meta as written. Used by
// every path that consumes or invalidates it (the halt itself, a new instruction).
func clearStopArm(m session.Meta) session.Meta {
	if m.StopAfterTurnAt == "" {
		return m
	}
	if written, ok := setStopArm(m.Name, false); ok {
		return written
	}
	m.StopAfterTurnAt = ""
	return m
}

// cancelStopArmOnNewPrompt releases the arm when a new prompt is delivered to the session.
//
// "Stop when you are done" is said about the work in flight. Anything typed or injected
// afterwards is work the user did not include in that sentence, so honouring the old arm
// would fold the session away in the middle of it. Cancelling is also the safe direction of
// the two: the cost of being wrong is a session that keeps running (visible, one press away
// from stopping) rather than one that vanished mid-instruction.
//
// Answers to a modal (keys / seq, an Interaction reply, a carried answer) deliberately do NOT
// come through here: they continue the armed turn rather than starting new work.
//
// A session over its spend budget (#1054) is the exception: the new prompt re-arms the stop at
// its own instant, so the turn it starts is allowed to finish and the session then stops again.
// Releasing it would let one prompt after the crossing run unbudgeted for as long as it is fed.
func cancelStopArmOnNewPrompt(name string) {
	m, ok := session.ReadMeta(name)
	if !ok {
		return
	}
	if rearmOverSpendCap(m, false) {
		return
	}
	if m.StopAfterTurnAt == "" {
		return
	}
	clearStopArm(m)
}

// rearmOverSpendCap is the budget half of cancelStopArmOnNewPrompt: a session over its spend cap
// gets the stop armed at the new prompt's own instant, and it reports whether m is over the cap.
// An Agent notice takes this half alone. A stop by the budget clears the arm and keeps the hit, so
// a notice into a session a watch started again finds no arm; without this its turn would run on
// unbudgeted, since the budget sweep arms nothing new for a hit it has already acted on.
//
// keepLive leaves a live arm as it is, owner and all: a notice is sent only into a session with
// no live arm, so one found now was set during the send (by the member, or the budget sweep), and
// taking it over would make a member's own arm go away when the budget is raised.
func rearmOverSpendCap(m session.Meta, keepLive bool) bool {
	if !overSpendCapArmed(m) {
		return false
	}
	// Re-checked under the meta mutex: a cap raised between the caller's read and here has
	// cleared the hit, and re-arming then would stop a session the user just let go on.
	UpdateSessionMeta(m.Name, func(c *session.Meta) bool {
		if !overSpendCapArmed(*c) {
			return false
		}
		if _, live := session.StopArmedAt(*c, time.Now()); keepLive && live {
			return false
		}
		c.StopAfterTurnAt, c.StopArmID = time.Now().Format(time.RFC3339), rand.Text()
		c.SpendCapArmAt, c.SpendCapArmPrev = c.StopAfterTurnAt, ""
		c.StopRunArmAt, c.StopRunAt = "", ""
		return true
	})
	return true
}

// StopArmedSession halts a session whose arm has come due. arm is the session.StopArmKey of the arm
// the caller judged to be due: one that replaced it since is for a later turn. Called by the report reconciler,
// which owns the "the turn has ended" decision; this side owns only the folding.
//
// The order is halt first, clear second. Clearing first and then failing to kill the pane
// would leave a session that was told to stop still running with nothing left to make it try
// again; this way a failed halt keeps the arm and the next sweep retries.
func StopArmedSession(name, arm string) error {
	m, ok := session.ReadMeta(name)
	if !ok {
		return nil // the session is gone; nothing to stop and nothing to report
	}
	if _, live := session.StopArmedAt(m, time.Now()); !live || session.StopArmKey(m) != arm {
		return nil // released, replaced or expired between the decision and here
	}
	halted, stopped, err := haltArmed(m) // consumes the arm itself, on every one of its exits
	if err != nil || !stopped {
		return err
	}
	if overSpendCapArmed(halted) {
		notifySpendCapStop(halted, sessionSpendOf(halted, time.Now()), false)
		return nil
	}
	notifyStopArmFired(halted)
	return nil
}

// notifyStopArmFired tells the notification centre that a session stopped itself.
//
// Without it the stop is only visible to someone already looking at the session list: the
// arm is usually set from inside the conversation, and the user who asked for it is, by the
// nature of the request, not watching. The stop is resumable, so what the message has to
// carry is that it happened and that the session can be picked back up.
func notifyStopArmFired(m session.Meta) {
	ev := notice.New("stop-after-turn", m.Name, m.Kind, session.Display(m))
	_ = notice.Put(ev)
}
