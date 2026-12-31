package sessionx

// What arrives for a session of a paused project (ADR 0158 decision 15). While the pause is in force
// the session takes the member's own input only, once the member has resumed it: anything else is
// refused, and a watch or a message that waits already goes on waiting. Those wait on after the pause,
// until the member takes them up, since its end starts no turn.

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/lifegate"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func init() { agents.HeldBack, agents.RunOver = heldBack, runOver }

// arrival is when an input that is not the member's came, or began to wait. Zero is the member's own.
type arrival struct {
	time.Time
	// run: a scheduled run that began then. No take-up lets it go on.
	run bool
}

// runAt is TurnInput.RunAt of the input.
func (a arrival) runAt() time.Time {
	if a.run {
		return a.Time
	}
	return time.Time{}
}

// peerBlockedPaused is the blocked_on of a message that waits behind those a pause holds back.
const peerBlockedPaused = "paused"

// errInjectPaused refuses an automatic text. Its senders drop the text rather than keep it for the
// end of the pause.
var errInjectPaused = &sendRefused{status: http.StatusConflict, code: errCodeProjectPaused,
	msg: "the project of this session is paused, so nothing was sent"}

// arrivalRefusal refuses what is not the member's own and came, or began to wait, at that time: a pause
// holds since then, or has come and gone. Zero is the member's own.
func arrivalRefusal(name string, arrived arrival) *SpawnRefusal {
	if arrived.IsZero() {
		return nil
	}
	m, st := readMetaDecide(name)
	if st == session.MetaUnreadable {
		return &SpawnRefusal{Status: http.StatusInternalServerError, Code: "meta_unreadable",
			Message: "the session's record could not be read, so nothing was sent"}
	}
	return heldBackRefusal(m, arrived)
}

func heldBackRefusal(m session.Meta, arrived arrival) *SpawnRefusal {
	if arrived.IsZero() {
		return nil
	}
	return refusedByPause(projectsHolding(m, func(p *projectx.Pause) bool {
		return p.HoldsBack(m.Name, arrived.Time) || arrived.run && p.Covers(arrived.Time)
	}))
}

func arrivalOf(origin agents.Origin) arrival {
	if origin.IsMember() {
		return arrival{}
	}
	return arrival{Time: time.Now()}
}

type arrivalKey struct{}

// arrivedOf is the arrival of the request's input, zero for the member's own (refusePaused).
func arrivedOf(ctx context.Context) arrival {
	at, _ := ctx.Value(arrivalKey{}).(arrival)
	return at
}

// pausedSince says whether the session's project was paused at that time or later.
func pausedSince(m session.Meta, at string) bool {
	t, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return false
	}
	held, _ := projectsHolding(m, func(p *projectx.Pause) bool { return p.Covers(t) })
	return len(held) > 0
}

// giveAnswer gives an answer unless a pause holds it off, the member's own too unless the member has resumed
// the session. The pause waits until give is through, and its stop then finds the turn.
func giveAnswer(name string, arrived arrival, give func() error) error {
	return pressUnlessPausedFor(name, false, arrived, give)
}

// answerAllowed is a first look, for a refusal that says why. The one that counts is giveAnswer's.
func answerAllowed(name string, arrived arrival) error {
	return giveAnswer(name, arrived, func() error { return nil })
}

// writeAnswerRefusal answers with err when it is a refusal of giveAnswer.
func writeAnswerRefusal(w http.ResponseWriter, err error) bool {
	var ref *sendRefused
	if !errors.As(err, &ref) {
		return false
	}
	httpx.WriteErr(w, ref.status, ref.code, ref.msg)
	return true
}

// pausedAnswerFeedback is what a chat button is told when its answer was refused.
func pausedAnswerFeedback(err error, en bool) (string, error) {
	var ref *sendRefused
	if errors.As(err, &ref) && ref.code == errCodeProjectPaused {
		return Fb(en, "プロジェクトが一時停止中のため、何も送信していません", "The project is paused, so nothing was sent"), nil
	}
	return "", err
}

// stoppedByPause says whether a send ended without its Enter because of a pause.
func stoppedByPause(err error) bool {
	var ref *sendRefused
	return errors.Is(err, errLeftByPause) || errors.As(err, &ref) && ref.code == errCodeProjectPaused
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
func refusedArrival(w http.ResponseWriter, name string, arrived arrival) bool {
	ref := arrivalRefusal(name, arrived)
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
	m, st := readMetaDecide(from)
	if st == session.MetaUnreadable {
		return arrivalRefusal(from, arrival{Time: time.Now()})
	}
	ref := pauseRefusal(m)
	if ref != nil && ref.Code == errCodeProjectPaused {
		ref.Message = "your own project is paused: until the user lifts the pause, this session cannot start, resume or message other sessions"
	}
	return ref
}

// byAssistant reports a request that an assistant's tool made.
func byAssistant(r *http.Request) bool { return r.URL.Query().Get(mcpx.ByQuery) == mcpx.ByAssistant }

// refusePaused refuses what a paused project takes neither from nor for its sessions.
func (c *inputRun) refusePaused() bool {
	delivery, queued := pendingDeliveryOf(c.r)
	// A message that was queued before its sender was paused goes on.
	if !queued {
		if ref := pausedSenderRefusal(c.req.PeerFrom); ref != nil {
			httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
			return false
		}
	}
	if c.byMember() && !c.isAuto() && !byAssistant(c.r) {
		return true
	}
	arrived := scheduledRunAt(c.r)
	if arrived.IsZero() {
		arrived = arrival{Time: time.Now()}
	}
	if queued {
		arrived = arrival{Time: delivery.queuedAt}
	}
	c.r = c.r.WithContext(context.WithValue(c.r.Context(), arrivalKey{}, arrived))
	return !refusedArrival(c.w, c.name, arrived)
}

// heldBack is agents.HeldBack. When in doubt, it holds.
func heldBack(name string, since time.Time) bool {
	m, st := session.ReadMetaState(name)
	return st == session.MetaUnreadable || st == session.MetaOK && heldBackFor(m, since)
}

// runOver is agents.RunOver.
func runOver(name string, since time.Time) (bool, error) {
	m, st := session.ReadMetaState(name)
	switch st {
	case session.MetaAbsent:
		return false, nil
	case session.MetaUnreadable:
		return false, errors.New("the session's record could not be read")
	}
	held, err := projectsHolding(m, func(p *projectx.Pause) bool { return p.Covers(since) })
	return len(held) > 0, err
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

// noteHeldBack tells the listed rows which pauses hold something back for them that the member can take
// up. It reads the projects once for the whole list, and looks at what waits only for a session under a
// pause that has ended and is not taken up.
func noteHeldBack(rows []session.Session, metas map[string]session.Meta) {
	pauses, err := projectx.Pauses()
	if err != nil || len(pauses) == 0 {
		return
	}
	for i := range rows {
		if m, ok := metas[rows[i].Name]; ok {
			rows[i].HeldByPause = pausesToTakeUp(m, projectsOverIn(m, metas), pauses)
		}
	}
}

func pausesToTakeUp(m session.Meta, over []string, pauses map[string]*projectx.Pause) (held []string) {
	var ended []string
	for _, id := range over {
		p := pauses[id]
		if p.InForce() {
			return nil // a take-up is refused
		}
		if p.HoldsBack(m.Name, time.Time{}) {
			ended = append(ended, id)
		}
	}
	if len(ended) == 0 {
		return nil
	}
	waits := waitingSince(m.Name)
	for _, id := range ended {
		if slices.ContainsFunc(waits, func(since time.Time) bool { return pauses[id].HoldsBack(m.Name, since) }) {
			held = append(held, id)
		}
	}
	return held
}

// waitingSince has when the oldest of each kind of thing that can wait for the member came. It reads no
// project, since a list asks for many sessions.
func waitingSince(name string) (at []time.Time) {
	if since, ok := watchWaitsSince(name); ok {
		at = append(at, since)
	}
	if q := agents.PendingPeers(name); len(q) > 0 {
		at = append(at, q[0].QueuedAt)
	}
	if since, ok := agents.OldestHoldable(name); ok {
		at = append(at, since)
	}
	return at
}

var takeUps sync.Map // session name -> *sync.Mutex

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
	// One at a time for a session: a note that a failed start takes back must not be one that another
	// request goes by.
	l, _ := takeUps.LoadOrStore(q.Session, &sync.Mutex{})
	l.(*sync.Mutex).Lock()
	defer l.(*sync.Mutex).Unlock()
	if !hasHeldBack(m) {
		httpx.WriteErr(w, http.StatusConflict, "nothing_held", "nothing waits for this session any more")
		return
	}
	undo, err := noteTakenUp(r.Context(), m)
	if errors.Is(err, projectx.ErrPaused) {
		ref := refusedByPause([]string{m.ProjectID}, nil)
		httpx.WriteErr(w, ref.Status, ref.Code, ref.Message)
		return
	}
	if err != nil {
		projectx.AnswerPause(w, projectx.Project{}, err)
		return
	}
	// A Managed session gets its held inputs from a resume, which the start of a live one skips.
	ok := false
	if m.DriverKind() == session.DriverManaged && SessionAlive(m) {
		ok = feedLive(w, r, m)
	} else {
		ok = startSession(w, r, q.Session, toStart)
	}
	if !ok {
		undo() // so that the member can press again, and no other start lets it go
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

// noteTakenUp notes it on every pause over the session, or refuses with ErrPaused while one is in
// force. undo takes back what this call has noted.
func noteTakenUp(ctx context.Context, m session.Meta) (undo func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, pauseChange)
	defer cancel()
	noted := map[string]string{}
	undo = func() {
		defer agents.ChangeHold()() // a writer may have looked while the note stood
		ctx, cancel := context.WithTimeout(context.Background(), pauseChange)
		defer cancel()
		for id, pause := range noted {
			if err := projectx.NoteNotTakenUp(ctx, id, pause, m.Name); err != nil {
				log.Printf("session %s: what waited for it is not held back again: %v", m.Name, err)
			}
		}
	}
	for _, id := range projectsOver(m) {
		pause, err := projectx.NoteTakenUp(ctx, id, m.Name)
		if err != nil {
			undo()
			return nil, err
		}
		if pause != "" {
			noted[id] = pause
		}
	}
	return undo, nil
}
