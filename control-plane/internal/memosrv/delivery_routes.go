package memosrv

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/memoafter"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- Fire now: Console only ------------------------------------------------------------------

// fire (POST /api/memo-queues/{categoryId}/fire) reserves a slot of the queue and claims its
// oldest pending messages in one transaction, and answers 202 with the delivery. The send
// happens on the scheduler's next tick: a cold wake does not fit in a request. enabled gates
// the automatic fires of a later step, not this press. An instruction is required.
func (a memoAPI) fire(w http.ResponseWriter, r *http.Request, res *Workspace) {
	a.fireTarget(w, r, res, "")
}

// fireOne (POST /api/memo-queues/{categoryId}/fire/{memoId}) is the same press for one named
// message: it claims that message alone (see memoReserveAndClaim). It is a route of its own, not
// a body on fire, because a Control Plane that predates it must answer 404 and start nothing: a
// replica that ignored the body would claim the oldest messages instead and answer 202.
func (a memoAPI) fireOne(w http.ResponseWriter, r *http.Request, res *Workspace) {
	a.fireTarget(w, r, res, r.PathValue("memoId"))
}

func (a memoAPI) fireTarget(w http.ResponseWriter, r *http.Request, res *Workspace, only string) {
	d, runLimit, aerr := memoFireNow(r.Context(), a.cp, res, r.PathValue("categoryId"), only)
	if aerr != nil {
		if aerr.Code == errCodeMemoQueueMemberLimit {
			writeJSON(w, aerr.Status, map[string]any{
				"error":    map[string]string{"code": aerr.Code, "message": aerr.Message},
				"runLimit": runLimit,
			})
			return
		}
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusAccepted, memoDeliveryToDTO(d))
}

// memoFireNow is the reservation and the claim. only, when set, is the one message the press is
// for (see memoReserveAndClaim). The running-session count of the quota is read
// before the transaction (an Agent call does not belong under the membership lock), and the
// deliveries not yet sent are added to it inside, where they cannot change.
func memoFireNow(ctx context.Context, cp CP, res *Workspace, categoryID, only string) (store.MemoDelivery, int, *APIError) {
	on, err := cp.Store().GetTenantMemoQueues(ctx, res.MV.TenantID)
	if err != nil {
		return store.MemoDelivery{}, 0, internalErr(err)
	}
	disabled := &APIError{http.StatusConflict, errCodeMemoQueuesDisabled, "your tenant has not turned memo queues on"}
	if !on {
		return store.MemoDelivery{}, 0, disabled
	}
	running, limit := -1, 0
	if !cp.NativeRuntime() {
		limit = cp.SessionLimit(ctx, res)
		if limit > 0 && res.RT.State(ctx) == "running" {
			if n, err := cp.CountSessions(ctx, res.RT); err == nil {
				running = n
			}
		}
	}
	var out store.MemoDelivery
	var refusal *APIError
	var runLimit int
	err = cp.Store().MemoTxSwitch(ctx, res.MV.MembershipID, func(tx store.MemoTxOps) error {
		on, err := tx.LockTenantSwitch()
		if err != nil {
			return err
		}
		if !on {
			refusal = disabled
			return nil
		}
		capacity, err := tx.MemoRunCapacity(categoryID)
		if err != nil {
			return err
		}
		runLimit = capacity.Limit
		d, aerr, err := memoReserveAndClaim(tx, categoryID, only, capacity, running, limit, false)
		if err != nil {
			return err
		}
		// A refusal still commits: the messages it put back to held stay held.
		out, refusal = d, aerr
		return nil
	})
	if err != nil {
		return store.MemoDelivery{}, 0, memoTxResult(err)
	}
	return out, runLimit, refusal
}

// The reasons a press for one message is refused with errCodeMemoQueueMemoNotReady. They are the
// answer's text for an API client; the Console words the refusal from its own catalogue and reads
// the list again, which then shows the memo's actual state.
const (
	memoNotReadyHeld          = "it is held and has to be released first"
	memoNotReadyClaimed       = "it is already part of a run"
	memoNotReadyPrerequisites = "its prerequisites are not finished"
	memoNotReadyScheduled     = "its start time has not come"
	memoNotReadyDeferred      = "it was handed back and waits for its time"
)

// memoReserveAndClaim uses capacity read inside the same MemoTx. only, when set, makes the claim a batch of exactly that
// message: it goes through every check a message of the oldest-first claim goes through, and one it
// fails is refused with the reason (errCodeMemoQueueMemoNotReady), never replaced by another
// message. A message that is not in this queue (or not this member's) is a 404.
// auto marks a delivery the dispatcher fires by itself. running is the member's running metered sessions
// (-1 when unknown, then the quota is not checked, as the Console's create does), limit the
// max_sessions cap (0 = none).
func memoReserveAndClaim(tx store.MemoTxOps, categoryID, only string, capacity store.MemoRunCapacity, running, limit int, auto bool) (store.MemoDelivery, *APIError, error) {
	none := store.MemoDelivery{}
	c, ok, err := tx.GetCategory(categoryID)
	if err != nil {
		return none, nil, err
	}
	var q store.MemoQueue
	if ok {
		q, ok, err = tx.GetQueue(c.ID)
		if err != nil {
			return none, nil, err
		}
	}
	if !ok {
		return none, &APIError{http.StatusNotFound, "not_found", "queue not found"}, nil
	}
	if only != "" {
		// The target comes before every constraint of the queue: a message that is not here is a 404
		// whatever the queue's slots and quota say, so a stale id never reads as "slots full".
		target, found, err := tx.GetMemo(only)
		if err != nil {
			return none, nil, err
		}
		if !found || target.Repo != c.Repo || target.Category != c.Name {
			return none, &APIError{http.StatusNotFound, "not_found", "message not found in this queue"}, nil
		}
	}
	if strings.TrimSpace(q.Instruction) == "" {
		return none, &APIError{http.StatusConflict, errCodeMemoQueueNoInstruction, "a queue without an instruction cannot fire"}, nil
	}
	if _, ok := memoQueuePlace(c.Repo); !ok {
		return none, &APIError{http.StatusConflict, errCodeMemoQueueBadRepo, "the queue's repository is not a folder under repos, nor a space"}, nil
	}
	switch memoPlaceTaken(q, capacity) {
	case "category":
		return none, &APIError{http.StatusConflict, errCodeMemoQueueNoSlot,
			fmt.Sprintf("every slot of this queue is taken (%d of %d)", capacity.QueueOpen, q.MaxActive)}, nil
	case "member":
		return none, &APIError{http.StatusConflict, errCodeMemoQueueMemberLimit,
			fmt.Sprintf("your auto-run limit is %d across all categories (%d open)", capacity.Limit, capacity.Open)}, nil
	}
	if limit > 0 {
		// The deliveries not yet sent have no session to count yet. With the running count
		// unknown (the workspace is not running) they are still a lower bound.
		unsent, err := tx.CountUnsentDeliveries()
		if err != nil {
			return none, nil, err
		}
		if running < 0 {
			running = 0
		}
		if running+unsent >= limit {
			return none, &APIError{http.StatusTooManyRequests, errCodeQuotaSessions,
				fmt.Sprintf("concurrent session limit reached (%d running, %d starting, max %d)", running, unsent, limit)}, nil
		}
	}
	rows, err := tx.ListMemosIn(c.Repo, c.Name)
	if err != nil {
		return none, nil, err
	}
	memoSortOldestFirst(rows)
	now := store.DeliveryTS(time.Now())
	d := store.MemoDelivery{ID: store.NewID(), QueueID: c.ID, State: store.DeliveryClaimed, MessageIDs: []string{},
		CreatedAt: now, UpdatedAt: now, Auto: auto}
	// The pick is pure (pick.go); this function applies it. Every message of the batch is checked
	// before anything is claimed: a refusal commits (the holds stay), so a claim made before it would
	// be left with no delivery.
	clock := time.Now()
	pick := memoPickBatch(memoPickInput{Queue: q, Rows: rows, Only: only, Auto: auto, Now: clock,
		Eligible: memoafter.EligibleIn(memoafter.TxLookup(tx, rows, clock))})
	for _, h := range pick.Holds {
		if h.Kind == memoHoldRecipe {
			h.Memo = memoHeldForRecipe(h.Memo, h.Why)
		}
		if err := tx.WriteMemo(h.Memo); err != nil {
			return none, nil, err
		}
	}
	if pick.Refusal != nil {
		return none, pick.Refusal, nil
	}
	batch := pick.Batch
	for _, m := range batch {
		won, err := tx.ClaimMemo(m, d.ID)
		if err != nil {
			return none, nil, err
		}
		if won {
			d.MessageIDs = append(d.MessageIDs, m.ID)
		}
	}
	if len(d.MessageIDs) == 0 {
		return none, &APIError{http.StatusConflict, errCodeMemoQueueNothingPending, "nothing in this queue is waiting to be sent"}, nil
	}
	if err := tx.InsertDelivery(d); err != nil {
		return none, nil, err
	}
	if q.Draining {
		// Fire now or by itself: if this batch returns as not sent, the drain it belonged to
		// goes on (ReturnDeliveryMessages).
		if err := tx.MarkDeliveryDrain(d.ID); err != nil {
			return none, nil, err
		}
	}
	return d, nil, nil
}

// listDeliveries (GET /api/memo-queues/{categoryId}/deliveries, and the same read on
// /internal/memo-queues for the fleet operator): a queue's deliveries, newest first, at most
// memoDeliveryListMax. With ?include=open the answer also holds every delivery that is not
// closed, however old (one read, so one snapshot), so a view that lists live runs never loses one
// to the limit. ?closed_since=<RFC3339 time> implies include=open and adds every delivery closed at
// or after that time, so a run that closed after it left the newest fifty still shows its end;
// a time that does not parse is a 400. The token face leaves out the sessions' hand-back reasons.
func (a memoAPI) listDeliveries(via memoVia) func(http.ResponseWriter, *http.Request, store.Identity, store.MembershipView) {
	return func(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
		list := a.store.ListMemoDeliveries
		if r.URL.Query().Get("include") == "open" {
			list = a.store.ListMemoDeliveriesWithOpen
		}
		var ds []store.MemoDelivery
		var err error
		if r.URL.Query().Has("closed_since") {
			t, perr := time.Parse(time.RFC3339Nano, r.URL.Query().Get("closed_since"))
			// A bound past year 9999 would format wider than every stored stamp and match none of
			// the text order's expectations; refuse it.
			bound := ceilMicro(t).UTC()
			if perr != nil || bound.Year() > 9999 {
				writeAPIErr(w, &APIError{http.StatusBadRequest, "bad_request", "closed_since must be an RFC 3339 time"})
				return
			}
			ds, err = a.store.ListMemoDeliveriesClosedSince(r.Context(), mv.MembershipID, r.PathValue("categoryId"), memoDeliveryListMax, store.DeliveryTS(bound))
		} else {
			ds, err = list(r.Context(), mv.MembershipID, r.PathValue("categoryId"), memoDeliveryListMax)
		}
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		out := make([]DeliveryDTO, 0, len(ds))
		for _, d := range ds {
			dto := memoDeliveryToDTO(d)
			// A session's reason for handing a message back is the person's to read (ADR 0137,
			// section on hand-backs): the token face is every session's, so it never carries one.
			if via.face == memoFaceToken && dto.Defer != nil {
				dto.Defer.Reason = ""
			}
			out = append(out, dto)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// ceilMicro rounds t up to the microsecond a stored stamp has, so a bound that falls between two
// stamps never admits the one before it.
func ceilMicro(t time.Time) time.Time {
	if f := t.Truncate(time.Microsecond); !f.Equal(t) {
		return f.Add(time.Microsecond)
	}
	return t
}

// endDelivery (POST /api/memo-queues/{categoryId}/deliveries/{id}/end) finishes an open run by a
// person's word: the delivery closes as "ended" (which frees its slot, the slot being any
// delivery not closed) and its session tree is retired by the durable retire pass, unconditionally.
// The session is stopped, never archived, so the run is not recorded as an abort. One conditional
// write on the delivery's own row decides it, so a second press, or a press after the tick closed
// the run, changes nothing and answers the run as it is. A run that has no session yet (claimed,
// sending) is refused: the tick settles those by itself. Scoped by the membership lock, so a run of
// another member or queue is not found. Console only.
func (a memoAPI) endDelivery(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	queueID, id := r.PathValue("categoryId"), r.PathValue("id")
	var out store.MemoDelivery
	err := a.store.MemoTx(r.Context(), mv.MembershipID, func(tx store.MemoTxOps) error {
		cur, ok, err := tx.GetDelivery(id)
		if err != nil {
			return err
		}
		if !ok || cur.QueueID != queueID {
			return memoTxFail(&APIError{http.StatusNotFound, "not_found", "run not found"})
		}
		out = cur
		switch cur.State {
		case store.DeliveryClosed:
			return nil
		case store.DeliveryOpen:
		default:
			return memoTxFail(&APIError{http.StatusConflict, "delivery_not_open", "the run has not started a session yet"})
		}
		won, err := tx.MoveDelivery(id, store.DeliveryOpen, store.DeliveryClosed, "", store.DeliveryEnded, store.DeliveryTS(time.Now()))
		if err != nil {
			return err
		}
		// SetDeliveryRetireForced also marks the retire pending, so no separate pending write.
		if won {
			if err := tx.SetDeliveryRetireForced(id); err != nil {
				return err
			}
		}
		// Re-read: a lost move (the tick closed it first) must answer the row as it is now.
		out, _, err = tx.GetDelivery(id)
		return err
	})
	if aerr := memoTxResult(err); aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	writeJSON(w, http.StatusOK, memoDeliveryToDTO(out))
}
