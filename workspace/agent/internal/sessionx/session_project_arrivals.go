package sessionx

// What arrives for a session of a paused project (ADR 0158 decision 15). While the pause is in force
// the session takes the member's own input only, once the member has resumed it: anything else is
// refused, and a watch or a message that waits already goes on waiting. Those wait on after the pause,
// until the member takes them up, since its end starts no turn.

import (
	"context"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func init() { agents.HeldBack = heldBack }

// peerBlockedPaused is the blocked_on of a message that waits behind those a pause holds back.
const peerBlockedPaused = "paused"

// errInjectPaused refuses an automatic text. Its senders drop the text rather than keep it for the
// end of the pause.
var errInjectPaused = &sendRefused{status: http.StatusConflict, code: errCodeProjectPaused,
	msg: "the project of this session is paused, so nothing was sent"}

// arrivalRefusal refuses what is not the member's own input.
func arrivalRefusal(name string) *SpawnRefusal {
	m, st := readMetaDecide(name)
	if st == session.MetaUnreadable {
		return &SpawnRefusal{Status: http.StatusInternalServerError, Code: "meta_unreadable",
			Message: "the session's record could not be read, so nothing was sent"}
	}
	return pauseRefusal(m)
}

func errOfArrival(ref *SpawnRefusal) error {
	switch {
	case ref == nil:
		return nil
	case ref.Code == errCodeProjectPaused:
		return errInjectPaused
	}
	return &sendRefused{status: ref.Status, code: ref.Code, msg: ref.Message}
}

// refusedArrival answers the request when it is refused.
func refusedArrival(w http.ResponseWriter, name string) bool {
	ref := arrivalRefusal(name)
	if ref != nil {
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
	}
	return ref != nil
}

// pausedSenderRefusal refuses a message, or the start for one, from a session of a paused project.
func pausedSenderRefusal(from string) *SpawnRefusal {
	if !session.ValidName(from) {
		return nil
	}
	ref := arrivalRefusal(from)
	if ref != nil && ref.Code == errCodeProjectPaused {
		ref.Message = "your own project is paused: until the user lifts the pause, this session cannot start, resume or message other sessions"
	}
	return ref
}

// byAssistant reports a request that an assistant's tool made.
func byAssistant(r *http.Request) bool { return r.URL.Query().Get(mcpx.ByQuery) == mcpx.ByAssistant }

// refusePaused refuses what a paused project takes neither from nor for its sessions.
func (c *inputRun) refusePaused() bool {
	// A message that was queued before its sender was paused goes on.
	if _, queued := pendingDeliveryOf(c.r); !queued {
		if ref := pausedSenderRefusal(c.req.PeerFrom); ref != nil {
			httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
			return false
		}
	}
	own := c.byMember() && !c.isAuto() && !byAssistant(c.r)
	return own || !refusedArrival(c.w, c.name)
}

// heldBack is agents.HeldBack. When in doubt, it holds.
func heldBack(name string, since time.Time) bool {
	m, st := session.ReadMetaState(name)
	return st == session.MetaUnreadable || st == session.MetaOK && heldBackFor(m, since)
}

func heldBackFor(m session.Meta, since time.Time) bool {
	held, err := projectsHolding(m, func(p *projectx.Pause) bool { return p.HoldsBack(m.Name, since) })
	return err != nil || len(held) > 0
}

// peersHeldBack says whether the messages queued for m wait for the member. One that was sent after
// the pause waits behind the older ones.
func peersHeldBack(m session.Meta) bool {
	q := agents.PendingPeers(m.Name)
	return len(q) > 0 && heldBackFor(m, q[0].QueuedAt) || agents.HeldBackWaiting(m.Name)
}

// watchWaitsSince is replaceable by tests, which have no engine.
var watchWaitsSince = func(owner string) (time.Time, bool) { return watchEngine().WaitsSince(owner) }

func watchHeldBack(m session.Meta) bool {
	if !heldBackFor(m, time.Time{}) {
		return false // no pause, or one whose events are taken up: spares the look at the engine
	}
	since, ok := watchWaitsSince(m.Name)
	return !ok || heldBackFor(m, since)
}

// hasHeldBack says whether something waits for the member to take it up.
func hasHeldBack(m session.Meta) bool {
	since, ok := watchWaitsSince(m.Name)
	return ok && heldBackFor(m, since) || peersHeldBack(m)
}

// HandleProjectTakeUp is POST /projects/take-up: the member lets go what a pause that has ended still
// holds back for one session. It starts the session if it is stopped, and is the only thing that does.
func HandleProjectTakeUp(w http.ResponseWriter, r *http.Request) {
	var q projectResumeReq
	if !decodeProjectReq(w, r, &q) {
		return
	}
	if !session.ValidName(q.Session) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	m, st := readMetaDecide(q.Session)
	switch {
	case st == session.MetaUnreadable:
		writeStartMetaUnreadable(w, false)
		return
	case st == session.MetaAbsent:
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+q.Session)
		return
	case m.Archived:
		httpx.WriteErr(w, http.StatusConflict, errCodeSessionArchived, errSessionArchived.Error())
		return
	}
	if !hasHeldBack(m) {
		httpx.WriteErr(w, http.StatusConflict, "nothing_held", "nothing waits for this session any more")
		return
	}
	if err := noteTakenUp(r.Context(), m); err != nil {
		projectx.AnswerPause(w, projectx.Project{}, err)
		return
	}
	// A Managed session gets its held inputs from a resume, which the start of a live one skips.
	if m.DriverKind() == session.DriverManaged && SessionAlive(m) {
		if !feedLive(w, r, m) {
			return
		}
	} else if !startSession(w, r, q.Session, toStart) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, projectResumeWire{OK: true, Session: q.Session})
}

func feedLive(w http.ResponseWriter, r *http.Request, m session.Meta) bool {
	lease, err := lifegate.Enter(r.Context(), m.Name)
	if err != nil {
		writeGateErr(w, err)
		return false
	}
	defer lease.Release()
	d, ok := driverOf(m)
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "no_driver", "no driver for session kind "+m.Kind)
		return false
	}
	if _, err := resumeManagedDeliberate(d, m); err != nil {
		writeRuntimeErr(w, err)
		return false
	}
	return true
}

// noteTakenUp notes it on every ended pause over the session. One in force takes no note, and refuses
// the start.
func noteTakenUp(ctx context.Context, m session.Meta) error {
	ctx, cancel := context.WithTimeout(ctx, pauseChange)
	defer cancel()
	for _, id := range projectsOver(m) {
		if err := projectx.NoteTakenUp(ctx, id, m.Name); err != nil {
			return err
		}
	}
	return nil
}
