package memosrv

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- Overdue ---------------------------------------------------------------------------------

// memoOverdueKind is the notification kind of an overdue delivery.
const memoOverdueKind = "memo-delivery-overdue"

// taskHours is the overdue bound of the delivery's queue.
func (r *QueueRunner) taskHours(ctx context.Context, cache map[string]map[string]int, d store.MemoDelivery) int {
	byQueue, ok := cache[d.MembershipID]
	if !ok {
		byQueue = map[string]int{}
		cache[d.MembershipID] = byQueue
		qs, err := r.cp.Store().ListMemoQueues(ctx, d.MembershipID)
		if err != nil {
			log.Printf("memo queue: list queues of %s: %v", d.MembershipID, err)
		}
		for _, q := range qs {
			byQueue[q.CategoryID] = memoQueueTaskHours(q)
		}
	}
	if h, ok := byQueue[d.QueueID]; ok {
		return h
	}
	return memoQueueMaxTaskHoursDefault
}

// markOverdue notes, and tells the member once, that an open delivery passed its queue's
// max_task_hours. It returns d with OverdueAt set when the delivery is marked. Overdue frees
// nothing: it only lets the retire below begin. The notification goes first and is idempotent
// through its EventID, so two Control Planes, or a write that fails and is tried again, tell the
// member once.
func (r *QueueRunner) markOverdue(ctx context.Context, cache map[string]map[string]int, d store.MemoDelivery, now time.Time) store.MemoDelivery {
	if d.OverdueAt != "" {
		return d
	}
	since := d.OpenedAt
	if since == "" {
		since = d.CreatedAt
	}
	hours := r.taskHours(ctx, cache, d)
	if since > store.DeliveryTS(now.Add(-time.Duration(hours)*time.Hour)) {
		return d
	}
	label := d.QueueID
	if cats, err := r.cp.Store().ListCategories(ctx, d.MembershipID); err == nil {
		for _, c := range cats {
			if c.ID == d.QueueID {
				label = c.Repo + "/" + c.Name
			}
		}
	}
	payload, _ := json.Marshal(map[string]any{"delivery_id": d.ID, "queue_id": d.QueueID, "session": d.CurrentSession(),
		"label": label, "max_task_hours": hours})
	at := now.UTC().Format(time.RFC3339)
	if err := r.cp.Store().InsertNotification(ctx, store.Notification{
		EventID: "memo-overdue-" + d.ID, MembershipID: d.MembershipID, Kind: memoOverdueKind,
		TargetType: "memo-queue", TargetID: d.QueueID, DisplayName: label, Payload: string(payload), CreatedAt: at,
	}); err != nil {
		log.Printf("memo queue: delivery %s: notify overdue: %v", d.ID, err)
		return d
	}
	stamp := store.DeliveryTS(now)
	if _, err := r.cp.Store().MarkMemoDeliveryOverdue(ctx, d.ID, stamp); err != nil {
		log.Printf("memo queue: delivery %s: mark overdue: %v", d.ID, err)
		return d
	}
	d.OverdueAt = stamp
	return d
}

// retireOverdue retires the tree of an overdue delivery that still has its slot, once no session
// of the tree has shown progress for agentsession.BusyProgressLapse. It frees nothing by itself: the ordinary
// rule does, when the next report says that nothing holds the tree. An unconfirmed retire is
// repeated on the next tick, a confirmed one is not (progress seen later clears the record).
func (r *QueueRunner) retireOverdue(ctx context.Context, v *memoMemberView, d store.MemoDelivery, progress bool, now time.Time) {
	if d.OverdueAt == "" || d.RetiredAt != "" || progress || !v.report {
		return
	}
	last := d.OpenedAt
	if d.ProgressSeenAt > last {
		last = d.ProgressSeenAt
	}
	if last > store.DeliveryTS(now.Add(-agentsession.BusyProgressLapse)) {
		return
	}
	// Whatever the answer, only a retry-worthy one is repeated: a complete retire, a person who
	// took the session over (the Agent's word: released) and a fault that repeating cannot mend
	// are recorded, and progress seen later clears the record.
	// The mark is fixed with the first attempt: a retry whose answer was lost must carry the
	// condition of the first, not of the newer read this row has since kept.
	// One conditional write: it takes the mark of the report this decision was made on, and only while
	// that report is still the kept one; a newer report (or progress) kept first means nothing is
	// sent and the next tick decides again.
	fctx, fcancel := memoProgressCtx(ctx)
	mark, inc, gen, ok, ferr := r.cp.Store().FreezeDeliveryRetireMark(fctx, d.ID, d.HeldGen, d.ActMark, d.ActIncarnation)
	fcancel()
	if ferr != nil {
		log.Printf("memo queue: delivery %s: freeze the retire mark: %v", d.ID, ferr)
		return
	}
	if !ok {
		return
	}
	res := r.retire(ctx, v.res, d.CurrentSession(), mark, inc)
	if res != retireRepeat {
		wctx, cancel := memoProgressCtx(ctx)
		defer cancel()
		if _, err := r.cp.Store().MarkMemoDeliveryRetired(wctx, d.ID, store.DeliveryTS(time.Now()), gen); err != nil {
			log.Printf("memo queue: delivery %s: mark retired: %v", d.ID, err)
		}
	}
}

// --- Retire ----------------------------------------------------------------------------------

// retireWire is the Agent's answer to POST /sessions/{name}/retire (workspace/agent sessionx
// retireResp): the session and every session it started, each with what it could not end, and
// Complete, true only when every session was retired: none released, nothing unended.
type retireWire struct {
	Sessions []struct {
		Name    string `json:"name"`
		Stopped bool   `json:"stopped"`
		// Released: a person started the session (or one above it) after the retire began, and
		// the Agent left it and everything under it alone.
		Released bool     `json:"released"`
		Unended  []string `json:"unended"`
	} `json:"sessions"`
	Complete bool `json:"complete"`
}

// retireResult is what a retire call came to.
type retireResult string

const (
	// retireRepeat: no confirmation (no answer, an error, a wait that was cancelled, a session the
	// Agent could not end or stop). The call is safe to repeat and the caller does, next tick.
	retireRepeat retireResult = ""
	// retireConfirmed: the Agent said complete.
	retireConfirmed retireResult = "confirmed"
	// retireReleased: a person started the delivery's session after the retire began, and the
	// Agent left it alone. That is the Agent's word that the session is theirs now.
	retireReleased retireResult = "released"
	// retireDone: the root was stopped and everything under it that was not released is stopped
	// and ended, but a session below the root was released to a person. Not complete, and
	// repeating would only meet the same released session: the retire stops here.
	retireDone retireResult = "done"
	// retireFault: the Agent refused it as not a root (409 retire_not_root). A delivery's session
	// is always a root, so this is a fault, logged and not repeated.
	retireFault retireResult = "fault"
)

// retire asks the Agent to end everything that would start the session or the sessions it started
// and to stop them all, and reports what came of it. Only the Agent's own `complete` is a
// confirmation. A 404 is not one: a gateway or an Agent without the route answers it as well.
// That a session is gone is proven by a successful report that no longer lists it
// (retirePending), never by this call. The Agent runs one retire of a root at a time and makes
// a second request wait for the first, so the call keeps its own timeout, and a timeout or a
// cancelled wait (503 retire_wait_cancelled) is a repeat on a later tick.
func (r *QueueRunner) retire(ctx context.Context, res *Workspace, session string, actMark int64, incarnation string) retireResult {
	cctx, cancel := context.WithTimeout(ctx, memoRetireCallWait)
	defer cancel()
	// ifNoActSince is the actMark of the report the retire was decided on: the Agent leaves a
	// session a person started or typed into after that read, and answers it as released. No mark
	// (an Agent that sends none, a delivery never read with one) sends no body: the retire as
	// before, which an Agent without the condition would ignore anyway.
	var body io.Reader
	if actMark > 0 {
		// The incarnation rides with the mark: the Agent judges each session's act against it. None
		// stored (an older Agent, a row from before the upgrade) sends none, and the mark is compared as before.
		b, _ := json.Marshal(struct {
			IfNoActSince   int64  `json:"ifNoActSince"`
			ActIncarnation string `json:"actIncarnation,omitempty"`
		}{actMark, incarnation})
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost,
		res.RT.Endpoint()+"/sessions/"+url.PathEscape(session)+"/retire", body)
	if err != nil {
		return retireRepeat
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := r.cp.AgentClient().Do(req)
	if err != nil {
		log.Printf("memo queue: retire %s: %v", session, err)
		return retireRepeat
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusConflict && agentsession.ErrCode(b) == "retire_not_root" {
		log.Printf("memo queue: retire %s: the Agent says it is not a root, which a delivery's session always is", session)
		return retireFault
	}
	if resp.StatusCode != http.StatusOK {
		log.Printf("memo queue: retire %s: the Agent answered %s (%s)", session, resp.Status, agentsession.ErrCode(b))
		return retireRepeat
	}
	var out retireWire
	if json.Unmarshal(b, &out) != nil || len(out.Sessions) == 0 || out.Sessions[0].Name != session {
		return retireRepeat
	}
	if out.Complete {
		return retireConfirmed
	}
	if out.Sessions[0].Released {
		return retireReleased
	}
	released := false
	for _, s := range out.Sessions {
		if s.Released {
			released = true
			continue
		}
		if !s.Stopped || len(s.Unended) > 0 {
			log.Printf("memo queue: retire %s: %s is not done: %v", session, s.Name, s.Unended)
			return retireRepeat
		}
	}
	if released {
		return retireDone
	}
	return retireRepeat // not complete and nothing to explain it: do not guess
}

// retirePending retires the sessions of the deliveries a clean close left to it, until the Agent
// confirms. It never wakes a workspace: a stopped one, or one that does not answer or does not
// send the report, is left for a later tick. A session that works again is retired like any
// other: a watch that fired after a failed retire looks exactly like that, and it is the case the
// retire is for. What ends a pending retire is the Agent's word (complete, or released: a person
// started the session after the retire began) or the session's absence from a successful report,
// never elapsed time, which proves neither a person's resume nor that the retire is not needed.
// The result is stored with the delivery. Between our read and the Agent's start of the retire a
// person may resume the session: that window is #4218.
func (r *QueueRunner) retirePending(ctx context.Context, views map[string]*memoMemberView, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	ds, err := r.cp.Store().ListRetirePendingDeliveries(ctx)
	if err != nil {
		log.Printf("memo queue: list pending retires: %v", err)
		return
	}
	// Members go least recently tried first (see settle); a member's own deliveries stay oldest
	// first.
	byMember := map[string][]store.MemoDelivery{}
	order := r.retireOrder.arrange(memberOrder(ds, byMember))
	for _, id := range order {
		if ctx.Err() != nil {
			return
		}
		r.retireOrder.tried(id)
		for _, d := range byMember[id] {
			if ctx.Err() != nil {
				return
			}
			r.retireOne(ctx, views, d)
		}
	}
}

// retireOne retires the session of one pending delivery, from the member's view of this tick.
func (r *QueueRunner) retireOne(ctx context.Context, views map[string]*memoMemberView, d store.MemoDelivery) {
	v := r.view(ctx, views, d.MembershipID)
	if v == nil || !v.liveOK || !v.report {
		return
	}
	tree := deliveryTree(v.live, d.CurrentSession())
	if len(tree) == 0 {
		// A root missing from a report is a deleted session only when the report began after
		// the delivery closed: the tick's cached list may be older than the close (another
		// Control Plane created the session, read it clear twice and closed it after this
		// list was taken). The delivery was read as closed before this read begins, so a
		// fresh read is later than the close. Anything but a successful reporting answer
		// decides nothing.
		cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
		env, err := r.cp.AgentSessions(cctx, v.res.RT)
		cancel()
		if err != nil || !env.ReportsQueue() {
			return
		}
		tree = deliveryTree(env.Sessions, d.CurrentSession())
		if len(tree) == 0 {
			r.finishRetire(ctx, d, "gone", "")
			return
		}
	}
	if treeMovePending(tree) {
		return
	}
	res := r.retire(ctx, v.res, tree[0].Name, d.RetireActMark, d.RetireActIncarnation)
	if res != retireRepeat {
		r.finishRetire(ctx, d, string(res), tree[0].Name)
	}
}

// finishRetire ends a pending retire and keeps why: confirmed, released, done, gone or fault.
func (r *QueueRunner) finishRetire(ctx context.Context, d store.MemoDelivery, result, owner string) {
	// The Agent's answer (or the fresh read behind a gone) is in hand: recorded whatever is left of
	// the pass's budget.
	wctx, cancel := memoProgressCtx(ctx)
	defer cancel()
	if _, err := r.cp.Store().FinishDeliveryRetire(wctx, d.ID, store.DeliveryTS(time.Now()), result, owner); err != nil {
		log.Printf("memo queue: delivery %s: finish retire: %v", d.ID, err)
	}
}
