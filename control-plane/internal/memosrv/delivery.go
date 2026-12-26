package memosrv

// Message queues, step 1c (ADR 0137 section 6, issue #4163): a delivery is one fire of a queue.
// "Fire now" reserves a slot and claims the messages in one transaction, the scheduler's tick
// sends the claimed deliveries, reconciles the ones a restart or a lost answer left behind, and
// closes the open ones whose session is done.
//
// Two rules hold every step here together:
//   - A slot is reserved inside store.MemoTx, which takes the membership row's lock first. A
//     queue belongs to one member, so the queue's slots and the member-wide limit are both
//     counted and taken behind that one lock, on SQLite and on Postgres, by every Control Plane.
//   - Every move of a delivery's state is a conditional write on the delivery's own row
//     (store MoveDelivery). Only the writer whose write succeeded acts on the move. Elapsed time
//     alone never decides that an old worker will not send: it only decides who tries the write.
//
// Nothing is ever fired twice. A create that got no answer keeps its slot until the Agent's
// abandon answer settles it, and a timeout or a stopped workspace closes nothing.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentroutes"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoafter"
	"github.com/k-k1/agent-fleet/control-plane/internal/memorecipe"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoref"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// memoDeliveryListMax is how many deliveries GET .../deliveries answers.
	memoDeliveryListMax = 50
	// SendsPerTick bounds the queue sends one tick starts. They share the tick's
	// scheduler's concurrent fires with the schedules, and the tick waits for all of them, so
	// this is half of them: the schedules keep the other half whatever the queues hold.
	SendsPerTick = 2
	// memoSettleBudget bounds the reconciliation and closing pass of one tick, and
	// AgentCallWait each Agent call in it. Both run before the tick's fires start.
	// memoClosedTurnBudget bounds the pass that reads the first turns of closed deliveries, apart
	// from memoSettleBudget.
	// memoRetireReserve is the part of memoSettleBudget kept for the retire pass: the read pass
	// stops that much before the budget ends, so a slow workspace in it cannot keep the retire pass
	// from running, and the two together never take longer than memoSettleBudget before the tick's
	// fires start. Time the read pass leaves over goes to the retire pass.
	memoClosedTurnBudget = 20 * time.Second
	memoSettleBudget     = 60 * time.Second
	memoRetireReserve    = memoSettleBudget / 3
	AgentCallWait        = 15 * time.Second
	// memoRetireCallWait bounds one retire call: it stops every session of a tree.
	memoRetireCallWait = 30 * time.Second
	// memoDeliveryWriteWait bounds a delivery write made where no caller deadline applies (a
	// send after its Agent call). A write that times out decides nothing: the next tick
	// reconciles the delivery from its state.
	memoDeliveryWriteWait = 30 * time.Second
	// memoDeliverySendMargin is the part of a fire's time budget beyond the wait for the
	// Agent: the reservation, the create (AgentClient's two minutes) and slack.
	memoDeliverySendMargin = 10 * time.Minute
)

// The Agent's bounds on one item of a queue delivery (workspace/agent sessionx
// checkQueueDelivery). A message past them is refused by the Agent whole, so it is refused at
// the press instead, where the member can still edit it.
const (
	memoDeliveryItemBodyMax    = 64 << 10
	memoDeliveryAttachmentsMax = 20
	memoDeliveryPathMax        = 4096
)

// memoDeliveryItemProblem says why the Agent would refuse m as an item, "" when it would not.
func memoDeliveryItemProblem(m store.Memo) string {
	if len(m.Body) > memoDeliveryItemBodyMax {
		return fmt.Sprintf("its text is over %d bytes", memoDeliveryItemBodyMax)
	}
	if len(m.RefPath) > memoDeliveryPathMax {
		return fmt.Sprintf("its file path is over %d bytes", memoDeliveryPathMax)
	}
	switch memoEffectiveProvenance(m) {
	case store.MemoProvenanceMember, store.MemoProvenanceWorkspace, store.MemoProvenanceMCP:
	case store.MemoProvenanceCurator:
		if why := memoCuratorItemProblem(m); why != "" {
			return why
		}
	default:
		return "its origin cannot be sent to a session"
	}
	atts := parseMemoAttachments(m.Attachments)
	if strings.TrimSpace(m.Attachments) != "" && atts == nil {
		return "its attachments cannot be read"
	}
	if len(atts) > memoDeliveryAttachmentsMax {
		return fmt.Sprintf("it has more than %d attachments", memoDeliveryAttachmentsMax)
	}
	for _, a := range atts {
		if len(a.Path) > memoDeliveryPathMax || len(a.Name) > memoDeliveryPathMax || !filepath.IsAbs(a.Path) {
			return "an attachment's path or name cannot be sent"
		}
	}
	return ""
}

// memoCuratorSourcesMax is the most sources a curator item may name (the Agent's bound).
const memoCuratorSourcesMax = 100

// memoCuratorItemProblem says why a derived message is not what the Agent takes as a curator item:
// a plain text note whose sources' provenance and count are known. "" when it is.
func memoCuratorItemProblem(m store.Memo) string {
	switch {
	case m.Kind != "text" || m.RefPath != "" || m.RefKey != "" || m.Attachments != "":
		return "a derived message is a plain text note"
	case m.SourceProvenance != store.MemoProvenanceMember && m.SourceProvenance != store.MemoProvenanceWorkspace &&
		m.SourceProvenance != store.MemoProvenanceMCP:
		return "the origin of the notes it was derived from cannot be sent to a session"
	}
	if n := len(decodeIDs(m.DerivedFrom)); n < 1 || n > memoCuratorSourcesMax {
		return "the notes it was derived from cannot be counted"
	}
	return ""
}

// memoDeliveryKey is the durable Agent idempotency key of a delivery's create.
func memoDeliveryKey(deliveryID string) string { return "q_" + deliveryID }

// DeliveryDTO is a delivery on the wire. MessageIDs is never null.
type DeliveryDTO struct {
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Outcome    string   `json:"outcome"`
	Session    string   `json:"session"`
	MessageIDs []string `json:"messageIds"`
	CreatedAt  string   `json:"createdAt"`
	SentAt     string   `json:"sentAt"`
	ClosedAt   string   `json:"closedAt"`
	// HeldBy is why an open delivery still has its slot at the Agent's last report: machine,
	// person, limit, wakers or unknown, "" when nothing holds it (or no report was read: a
	// delivery of an Agent that does not report). HeldSession is the session of the tree that
	// holds it, HeldSeenAt when that read began.
	HeldBy      string `json:"heldBy"`
	HeldSession string `json:"heldSession"`
	HeldSeenAt  string `json:"heldSeenAt"`
	// HeldWakers names the watches and timers behind a heldBy of wakers (id and source), never
	// null, empty when none was listed (an older Agent or Control Plane row).
	HeldWakers []memoHeldWakerDTO `json:"heldWakers"`
	// Overdue is set once the delivery passed its queue's maxTaskHours, OverdueAt when.
	Overdue   bool   `json:"overdue"`
	OverdueAt string `json:"overdueAt"`
	// Auto is set for a delivery the dispatcher fired by itself.
	Auto bool `json:"auto"`
	// Retire is where the retire of a closed delivery's session stands: "pending", or how it
	// ended (confirmed, released: a person took the session over, done, gone, fault), "" when
	// none was needed.
	Retire string `json:"retire"`
	// FirstTurn is how the first turn of the delivery's session ended, null until it did.
	FirstTurn *memoFirstTurnDTO `json:"firstTurn"`
	// Answer is the first line of the last answer of the delivery's root session, read after the
	// close, and AnswerClass how it reads: done, partial, other, or unknown when it could not be
	// read (also once the window to read it ended). Both absent while it is not read yet, and for a
	// delivery that started no session.
	Answer      string `json:"answer,omitempty"`
	AnswerClass string `json:"answerClass,omitempty"`
	// Defer is the hand-back the delivery's session asked for (defer_queue_item), absent for
	// none. ReturnBlocked names the messages that stayed where they were because another message
	// of the queue holds their reference, and the message that does. ReturnedAt is when a person
	// returned the run's messages to the queue.
	Defer         *memoDeferDTO             `json:"defer,omitempty"`
	ReturnBlocked []store.MemoReturnBlocked `json:"returnBlocked,omitempty"`
	ReturnedAt    string                    `json:"returnedAt,omitempty"`
	// Refusal is the Agent's error for a create it refused because of the run's recipe (a
	// delivery closed as not sent), absent for any other delivery.
	Refusal *memoRefusalDTO `json:"refusal,omitempty"`
}

// memoRefusalDTO is the Agent's refusal of a delivery's create: its HTTP status and error, and
// the messages the refusal held for the member (HeldIDs, never null; Held when that is all of
// them). The others went back to wait for a retry.
type memoRefusalDTO struct {
	Status  int      `json:"status"`
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Held    bool     `json:"held"`
	HeldIDs []string `json:"heldIds"`
}

// memoDeferDTO is a delivery's hand-back request: the session's reason, the time it asked to wait
// for, when it asked (the Agent's clock) and, once closed, what the close made of it (applied, or
// the store.DeferDropped* reason it was dropped for; "" for a close that does not read one).
type memoDeferDTO struct {
	Reason    string `json:"reason"`
	NotBefore string `json:"notBefore"`
	At        string `json:"at"`
	Result    string `json:"result,omitempty"`
}

// memoFirstTurnDTO is the end of a delivery's first turn: outcome is clean, turn-failed or
// turn-aborted, and "" for a kind that records no reason.
type memoFirstTurnDTO struct {
	Outcome string `json:"outcome"`
	Ms      int64  `json:"ms"`
	EndedAt string `json:"endedAt"`
}

func memoDeliveryToDTO(d store.MemoDelivery) DeliveryDTO {
	return memoDeliveryToDTOAt(d, time.Now())
}

// memoDeliveryToDTOAt is memoDeliveryToDTO with the clock the answer's window is read against.
func memoDeliveryToDTOAt(d store.MemoDelivery, now time.Time) DeliveryDTO {
	ids := d.MessageIDs
	if ids == nil {
		ids = []string{}
	}
	out := DeliveryDTO{ID: d.ID, State: d.State, Outcome: d.Outcome, Session: d.CurrentSession(), MessageIDs: ids,
		CreatedAt: d.CreatedAt, SentAt: d.SentAt, ClosedAt: d.ClosedAt, Overdue: d.OverdueAt != "", OverdueAt: d.OverdueAt, Auto: d.Auto}
	if d.State == store.DeliveryOpen && d.Reported {
		out.HeldBy, out.HeldSession, out.HeldSeenAt = d.HeldBy, d.HeldSession, d.HeldSeenAt
		if d.HeldBy == store.HeldWakers {
			out.HeldWakers = heldWakersOf(d.HeldDetail)
		}
	}
	if out.HeldWakers == nil {
		out.HeldWakers = []memoHeldWakerDTO{}
	}
	if d.DeferAt != "" {
		out.Defer = &memoDeferDTO{Reason: d.DeferReason, NotBefore: d.DeferNotBefore, At: d.DeferAt, Result: d.DeferResult}
	}
	out.ReturnBlocked, out.ReturnedAt = store.ParseReturnBlocked(d.ReturnBlocked), d.ReturnedAt
	out.Retire = d.RetireResult
	if ref := store.ParseDeliveryRefusal(d.Refusal); ref != nil {
		out.Refusal = &memoRefusalDTO{Status: ref.Status, Code: ref.Code, Message: ref.Message, Held: d.RefusalHeld, HeldIDs: ref.Held}
		if out.Refusal.HeldIDs == nil {
			out.Refusal.HeldIDs = []string{}
		}
	}
	if d.RetirePending || (d.State == store.DeliveryClosed && d.Outcome == store.DeliveryClean && d.Reported && d.RetireResult == "") {
		out.Retire = "pending"
	}
	if d.TurnEndedAt != "" {
		out.FirstTurn = &memoFirstTurnDTO{Outcome: d.TurnOutcome, Ms: d.TurnMs, EndedAt: d.TurnEndedAt}
	}
	out.Answer, out.AnswerClass = d.AnswerHead, d.AnswerClass
	if d.AnswerClass == "" && d.State == store.DeliveryClosed && d.Session != "" {
		// Nothing reads it after the window: it will never be known.
		if closed, err := time.Parse(time.RFC3339Nano, d.ClosedAt); err == nil && now.Sub(closed) > memoAnswerWindow {
			out.AnswerClass = store.AnswerUnknown
		}
	}
	return out
}

// memoSpacePrefix marks a memo bucket that is a space (~/spaces/<folder>, ADR 0142) rather than a
// repository. A folder name under ~/repos is one path segment and cannot hold "/", so no
// repository's bucket can ever read as a space's.
const memoSpacePrefix = "spaces/"

// memoSpaceFolderMax bounds a space folder as the Agent's spacex.ValidFolder does.
const memoSpaceFolderMax = 48

// memoSpaceOf answers the space folder a bucket names, and false when the bucket is not a space
// (a repository name, "" or anything else). A bucket that starts with the prefix but names no
// valid folder is not a space either; memoQueuePlace refuses it.
func memoSpaceOf(repo string) (string, bool) {
	f, ok := strings.CutPrefix(repo, memoSpacePrefix)
	if !ok || f == "" || len(f) > memoSpaceFolderMax {
		return "", false
	}
	for i, r := range f {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '-' && i > 0:
		default:
			return "", false
		}
	}
	return f, true
}

// memoHasRepository reports whether a bucket names a repository: neither the common bucket nor a
// space. Only such a bucket has a settings file to read.
func memoHasRepository(repo string) bool {
	p, ok := memoQueuePlace(repo)
	return ok && p.dir != ""
}

// memoPlace is where a queue's sessions start. dir is relative to the workspace's home (the
// Agent joins a relative dir onto it) and set only for a repository; space is set only for a
// space, which the Agent resolves itself with the same checks as a Console launch into it.
type memoPlace struct {
	dir   string
	space string
}

// memoQueuePlace is the place a queue's bucket starts its sessions in. A repository name is a
// folder directly under ~/repos and resolves only to repos/<name>, never to a space of the same
// name; a space is named by memoSpacePrefix alone; "" (the common bucket) has neither. ok is false
// for anything else.
func memoQueuePlace(repo string) (memoPlace, bool) {
	if repo == "" {
		return memoPlace{}, true
	}
	if f, ok := memoSpaceOf(repo); ok {
		return memoPlace{space: f}, true
	}
	if repo == "." || repo == ".." || strings.ContainsAny(repo, `/\`) || filepath.Base(repo) != repo {
		return memoPlace{}, false
	}
	return memoPlace{dir: "repos/" + repo}, true
}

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

// --- The tick: send, reconcile, close ------------------------------------------------------

// QueueRunner sends, reconciles and closes deliveries. It wakes and waits the way a
// schedule's fire does, through the waker.
type QueueRunner struct {
	cp    CP
	waker Waker
	// budget is a fire's own time budget: a claimed or sending delivery older than it is
	// reconciled. It is above everything a live send waits for.
	budget time.Duration
	// settleBudget bounds one tick's settle and retire passes together (memoSettleBudget), and
	// retireReserve is the end of it kept for the retire pass (memoRetireReserve).
	settleBudget  time.Duration
	retireReserve time.Duration
	// staleReadMax is how old a session list may be when a delivery is decided on it; an older one
	// closes nothing (closeIfDoneReported).
	staleReadMax time.Duration
	// settleOrder and retireOrder keep which member each pass tried last, so that a pass that runs
	// out of budget inside one workspace starts with the members behind it on the next tick. They
	// live in this process only: fairness never needs them to agree between Control Planes, and
	// correctness never depends on them. Only the tick's goroutine touches them.
	settleOrder memoFairOrder
	retireOrder memoFairOrder
	// answerPlace and prPlace are where the answer pass's waited-for list and the PR snapshot
	// pass's list go on besides their head (memoResume). Only the tick's goroutine touches them.
	answerPlace memoResume
	prPlace     memoResume
	// tickViews is the settle pass's view of each member's workspace in this tick, which the
	// dispatch pass that follows reuses. A tick is one goroutine, so no lock.
	tickViews map[string]*memoMemberView
	// wakeJobs are the wakes made only to settle that this tick's dispatch pass decided on, and
	// tidyJobs the tidy runs it reserved. Both run in the tick's fire slots.
	wakeJobs []func(context.Context)
	tidyJobs []func(context.Context)
	// tidyCallWait is the wait for the Agent's tidy answer, memoTidyCallWait when zero.
	tidyCallWait time.Duration
	// prFailed is the members the PR snapshot pass of this tick resolved itself and could not
	// resolve, or whose session list could not be read. The answer pass after it resolves them
	// again, briefly (readAnswersOf), rather than taking the failure for its own. Only the tick's
	// goroutine touches it.
	prFailed map[string]bool
	// retry is the prFailed members whose rows the answer pass put off to resolve them again after
	// the rows of both lists.
	retry *memoRetrySet
}

// NewQueueRunner takes how long the waker waits for an Agent, 5 minutes when it is not set.
func NewQueueRunner(cp CP, waker Waker, ready time.Duration) *QueueRunner {
	if ready <= 0 {
		ready = 5 * time.Minute
	}
	return &QueueRunner{cp: cp, waker: waker, budget: ready + memoDeliverySendMargin, settleBudget: memoSettleBudget, retireReserve: memoRetireReserve, staleReadMax: memoSettleBudget}
}

// memoMemberView is what settle knows of one member's workspace in this tick.
type memoMemberView struct {
	res *Workspace
	// live is the Agent's session list, and liveOK whether it answered. mirrorOK is set
	// instead when the workspace is stopped, and mirror then holds the DB mirror's rows. With
	// neither, nothing is known of the sessions this tick: a workspace that runs but does not
	// answer, or one that is starting or stopping, proves no session done.
	live     []agentsession.Session
	liveOK   bool
	mirror   []agentsession.Session
	mirrorOK bool
	// report is set when the Agent that answered sends the queue report (queueReport): only
	// then do the rows say what would start a session, and may a delivery be closed on it and
	// its sessions retired. gens is the number the database handed out for each open delivery
	// of the member before that read began (the order of two reads, whatever the clocks say),
	// and readAt when it began by the local clock, for display.
	gens   map[string]int64
	report bool
	// refs is set when the Agent that answered can show an item that carries a reference.
	refs bool
	// tidy is set when the Agent that answered has the tidy endpoint and takes a derived message.
	tidy bool
	// prs is set when the Agent that answered has the PR snapshot endpoint (queuePRs).
	prs bool
	// defers is set when the Agent that answered reports the turn starts (queueDefer).
	defers bool
	readAt string
	// readDone is when the session list finished arriving by the local clock: a list that waited
	// behind a long tick is stale for the close decision.
	readDone time.Time
	// actMark is the envelope's actMark of that read, 0 when the Agent sent none.
	actMark int64
	// actIncarnation is the envelope's actIncarnation of that read: "" when the Agent sent none or
	// sent no mark, and then no incarnation is stored or sent.
	actIncarnation string
}

func (r *QueueRunner) Settle(ctx context.Context, now time.Time) []store.MemoDelivery {
	tick := ctx
	// One budget for both passes: the read pass ends retireReserve early, the retire pass at the end.
	rctx, rcancel := context.WithTimeout(tick, r.settleBudget)
	defer rcancel()
	ctx, cancel := context.WithTimeout(tick, r.settleBudget-min(r.retireReserve, r.settleBudget/3))
	defer cancel()
	ds, err := r.cp.Store().ListLiveMemoDeliveries(ctx)
	if err != nil {
		log.Printf("memo queue: list deliveries: %v", err)
		return nil
	}
	stale := store.DeliveryTS(now.Add(-r.budget))
	views := map[string]*memoMemberView{}
	r.tickViews = views // the dispatcher of this tick reads each workspace once, through the same views
	hours := map[string]map[string]int{}
	// Claimed deliveries need no workspace read, so they are settled first, in list order: the
	// stale ones are closed and the rest are the sends, oldest first. Nothing behind a slow member
	// can delay them or put a newer one of a queue ahead of an older one.
	var sends []store.MemoDelivery
	var reading []store.MemoDelivery
	for _, d := range ds {
		if ctx.Err() != nil {
			break
		}
		if d.State != store.DeliveryClaimed {
			reading = append(reading, d)
			continue
		}
		if d.CreatedAt < stale {
			// The worker that claimed it is gone or past its budget. If it still moves the
			// delivery to sending, it wins and this write loses: nothing is returned twice.
			r.closeNotSent(ctx, d, store.DeliveryClaimed)
			continue
		}
		if len(sends) < SendsPerTick {
			sends = append(sends, d)
		}
	}
	// The rest need the member's workspace, one read per member and tick. Members go least
	// recently tried first, so a workspace that eats the budget is not first again next tick.
	byMember := map[string][]store.MemoDelivery{}
	for _, id := range r.settleOrder.arrange(memberOrder(reading, byMember)) {
		if ctx.Err() != nil {
			break
		}
		r.settleOrder.tried(id)
		for _, d := range byMember[id] {
			if ctx.Err() != nil {
				break
			}
			switch d.State {
			case store.DeliverySending:
				if d.SentAt >= stale {
					continue
				}
				if v := r.view(ctx, views, d.MembershipID); v != nil && v.liveOK {
					r.reconcileSending(ctx, v, d)
				}
				// While the workspace is stopped, or the Agent does not answer, the delivery keeps
				// its slot: its session may exist.
			case store.DeliveryOpen:
				d = r.markOverdue(ctx, hours, d, now)
				if v := r.view(ctx, views, d.MembershipID); v != nil {
					r.closeIfDone(ctx, v, d, now)
				}
			}
		}
	}
	// The retire pass has the reserved end of the budget (and what the read pass left of the rest).
	r.retirePending(rctx, views, now)
	// A deferred close returns its messages only after its retire ended (defer.go).
	r.settleDeferred(rctx, views, now)
	// The first-turn pass has a budget of its own: the reads above may have used all of the pass's,
	// and a pass that never runs would leave the breaker blind.
	tctx, tcancel := context.WithTimeout(tick, memoClosedTurnBudget)
	r.collectClosedTurns(tctx, views, now)
	tcancel()
	// The PR snapshots have a budget of their own too: a dependent waits on them.
	// Each pass starts its budget after its own look-ups of stopped members (memoLookUpStopped).
	r.collectPRSnapshots(tick, views, now)
	r.collectAnswers(tick, views, now)
	return sends
}

// view resolves a member's workspace once per tick, without waking it.
func (r *QueueRunner) view(ctx context.Context, views map[string]*memoMemberView, membershipID string) *memoMemberView {
	return r.viewWait(ctx, views, membershipID, true)
}

// viewWait is view; with wait false a workspace build in progress (its build lock held) leaves the
// view empty at once instead of queueing behind it.
func (r *QueueRunner) viewWait(ctx context.Context, views map[string]*memoMemberView, membershipID string, wait bool) *memoMemberView {
	if v, ok := views[membershipID]; ok {
		return v
	}
	views[membershipID] = nil
	identityID, ok, err := r.cp.Store().IdentityIDForMembership(ctx, membershipID)
	if err != nil || !ok {
		return nil
	}
	resolve := r.cp.Resolve
	if !wait {
		resolve = r.cp.ResolveNoWait
	}
	res, aerr := resolve(ctx, identityID, membershipID)
	if aerr != nil {
		return nil
	}
	v := &memoMemberView{res: res}
	switch res.RT.State(ctx) {
	case "running":
		// The read is numbered before it begins: of two reads of one delivery, by any Control
		// Plane, the higher number is the later one. Without numbers nothing is kept.
		gerr := r.cp.Store().MemoTx(ctx, membershipID, func(tx store.MemoTxOps) (err error) {
			v.gens, err = tx.ReserveDeliveryReads()
			return err
		})
		if gerr != nil {
			log.Printf("memo queue: reserve reads of %s: %v", membershipID, gerr)
			v.gens = nil
		}
		v.readAt = store.DeliveryTS(time.Now())
		cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
		var env agentsession.Envelope
		env, err = r.cp.AgentSessions(cctx, res.RT)
		cancel()
		v.readDone = time.Now()
		v.live, v.liveOK, v.report = env.Sessions, err == nil, err == nil && env.ReportsQueue()
		v.refs = err == nil && env.ShowsReferences()
		v.tidy = err == nil && env.ShowsTidy()
		v.prs = err == nil && env.ReadsPRs()
		v.defers = err == nil && env.ReadsDefers()
		if v.liveOK {
			v.actMark = env.ActMark
			if env.ActMark > 0 {
				v.actIncarnation = env.ActIncarnation
			}
		}

	case "stopped":
		rows, err := r.cp.Store().ListSessions(ctx, res.WS.ID)
		if err != nil {
			break
		}
		v.mirrorOK = true
		for _, s := range rows {
			// A row the mirror still records as running says nothing about an end.
			row := agentsession.Session{Name: s.Name, Kind: s.Kind, Carried: s.Carried, Alive: s.State == "running",
				Origin: s.Origin, OriginSession: s.OriginSession, StoppedLimit: s.Move.StoppedLimit}
			row.ApplyMirrorMove(s.Move)
			v.mirror = append(v.mirror, row)
		}
	}
	views[membershipID] = v
	return v
}

// reconcileSending settles a sending delivery past its budget from the Agent's abandon answer.
// A lookup would not do: it answers not_found both for a key only reserved and for one it has
// no record of, and a create under a reserved key may still begin. Abandon settles the key
// under the lock a create begins under.
func (r *QueueRunner) reconcileSending(ctx context.Context, v *memoMemberView, d store.MemoDelivery) {
	status, body, ok := r.abandon(ctx, v.res, d.ID)
	if !ok {
		return // no answer, or not the Agent's: nothing is decided
	}
	switch {
	case status == http.StatusOK:
		if name := sessionNameOf(body); name != "" {
			r.open(ctx, d, name)
		}
	case status == http.StatusAccepted:
		// A create is in flight: the slot stays, and the next tick asks again.
	case status == http.StatusNotFound && agentsession.ErrCode(body) == "not_created":
		if ref := abandonedCreateRefusal(body); ref != nil {
			r.closeRefused(ctx, d, *ref)
			return
		}
		r.closeNotSent(ctx, d, store.DeliverySending)
	case status == http.StatusServiceUnavailable && agentsession.ErrCode(body) == "create_outcome_unknown":
		// No record, an unreadable one, or a create cut off by a restart: the session may
		// exist. Look for it by the delivery it carries, in a list read after the answer.
		cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
		env, err := r.cp.AgentSessions(cctx, v.res.RT)
		cancel()
		if err != nil {
			return
		}
		for _, s := range env.Sessions {
			if s.QueueDelivery == d.ID && s.Name != "" {
				name := s.Name
				if len(s.QueueReplaces) > 0 {
					name = s.QueueReplaces[0]
				}
				r.open(ctx, d, name)
				return
			}
		}
		r.closeUnknown(ctx, d)
	}
}

// abandon asks the Agent to settle the delivery's key. ok is false when there is no answer, or
// one that does not name the key: a gateway's or proxy's own error proves nothing.
func (r *QueueRunner) abandon(ctx context.Context, res *Workspace, deliveryID string) (int, []byte, bool) {
	key := memoDeliveryKey(deliveryID)
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost,
		res.RT.Endpoint()+"/sessions-idempotency/"+url.PathEscape(key)+"/abandon", nil)
	if err != nil {
		return 0, nil, false
	}
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := r.cp.AgentRelayClient().Do(req)
	if err != nil {
		return 0, nil, false
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.Header.Get(agentsession.CreateKeyHeader) != key {
		return 0, nil, false
	}
	return resp.StatusCode, b, true
}

func sessionNameOf(body []byte) string {
	var s struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(body, &s)
	return s.Name
}

// closeIfDone decides an open delivery for this tick. A workspace whose Agent sends the queue
// report gets the occupancy rule of ADR 0137 section 6 (closeIfDoneReported, and the kept last
// report while the workspace is stopped). Every other delivery keeps the rule that needs no
// report, and nothing is retired for it: an Agent that does not say what would start a session
// again cannot be told to end it either.
func (r *QueueRunner) closeIfDone(ctx context.Context, v *memoMemberView, d store.MemoDelivery, now time.Time) {
	switch {
	case v.liveOK && v.report:
		r.closeIfDoneReported(ctx, v, d, now)
	case !v.liveOK && v.mirrorOK && d.Reported:
		r.closeIfDoneKept(ctx, v, d)
	default:
		r.closeIfDoneUnreported(ctx, v, d, now)
	}
}

// closeIfDoneUnreported closes an open delivery whose session is done by what needs no report
// from the Agent: archived, deleted, stopped with no interaction carried, or idle on two
// consecutive ticks. A session where a machine is working, or a person has to act, keeps it
// open. The rows of other states (limited, unknown) keep it open too.
func (r *QueueRunner) closeIfDoneUnreported(ctx context.Context, v *memoMemberView, d store.MemoDelivery, now time.Time) {
	// A hand-back request is decided by a running Agent's report alone: the mirror can tell
	// neither a later turn nor a PR, so the delivery stays open for it (settleWake wakes it).
	if !v.liveOK && !v.mirrorOK {
		log.Printf("memo queue: delivery %s: skipped close tick: session list unreadable", d.ID)
	}
	if !v.liveOK && d.DeferAt != "" {
		r.markIdle(ctx, d, 0)
		return
	}
	if !v.liveOK && !v.mirrorOK {
		// No observation this tick: the idle ticks are no longer consecutive.
		r.markIdle(ctx, d, 0)
		return
	}
	rows := v.live
	if !v.liveOK {
		rows = v.mirror
	}
	tree := deliveryTree(rows, d.CurrentSession())
	if treeMovePending(tree) {
		r.markIdle(ctx, d, 0)
		return
	}
	var row *agentsession.Session
	if len(tree) != 0 {
		row = tree[0]
	}
	switch {
	case row == nil:
		if v.liveOK && r.deliveryRootStillMissing(ctx, v, d) {
			r.closeOpen(ctx, d, store.DeliveryAborted)
		}
	case row.Archived:
		r.closeOpen(ctx, d, store.DeliveryAborted)
	case !row.Alive:
		if row.Carried == "" {
			r.closeOpen(ctx, d, store.DeliveryClean)
		} else {
			r.markIdle(ctx, d, 0)
		}
	case row.State == agentsession.StateIdle && row.CarriedLive == "" && agentsession.ActivityAt(*row, now, 0) == agentsession.ActivityIdleWait:
		if d.IdleTicks >= 1 {
			r.closeOpen(ctx, d, store.DeliveryClean)
		} else {
			r.markIdle(ctx, d, 1)
		}
	default:
		r.markIdle(ctx, d, 0)
	}
}

// --- Occupancy: the delivery's tree, what holds it, and what closing does ---------------------

// deliveryTree walks the run's current sessions. A committed move replaces a node while both
// its earlier and current names can still have children. A pending move leaves the source in
// place.
func deliveryTree(rows []agentsession.Session, root string) []*agentsession.Session {
	byName := make(map[string]*agentsession.Session, len(rows))
	next := map[string]string{}
	for i := range rows {
		s := &rows[i]
		byName[s.Name] = s
		if s.QueueSuccessor != "" {
			next[s.Name] = s.QueueSuccessor
		} else if s.MovedTo != "" {
			next[s.Name] = s.MovedTo
		}
	}
	for _, s := range rows {
		to := s.Name
		for i := len(s.QueueReplaces) - 1; i >= 0; i-- {
			from := s.QueueReplaces[i]
			next[from] = to
			to = from
		}
	}
	current := func(name string) string {
		cur := name
		for i := 0; next[cur] != ""; i++ {
			if i >= len(next) {
				return name
			}
			cur = next[cur]
		}
		return cur
	}
	head := byName[current(root)]
	if head == nil {
		return nil
	}
	// Old Agents send only MovedTo. Include those edges in the identity of a read too.
	for from := range next {
		if row := byName[current(from)]; row != nil && len(row.QueueReplaces) == 0 && row.Name != from {
			replacement := *row
			replacement.QueueReplaces = []string{from}
			byName[row.Name] = &replacement
		}
	}
	head = byName[head.Name]
	children := map[string][]*agentsession.Session{}
	for i := range rows {
		s := &rows[i]
		if s.Origin == "session" && s.OriginSession != "" {
			parent := current(s.OriginSession)
			if child := byName[current(s.Name)]; child != nil {
				if child.Origin != "session" || child.OriginSession != parent {
					projected := *child
					projected.Origin, projected.OriginSession = "session", parent
					child = &projected
				}
				children[parent] = append(children[parent], child)
			}
		}
	}
	seen := map[string]bool{head.Name: true}
	out := []*agentsession.Session{head}
	for i := 0; i < len(out); i++ {
		for _, child := range children[out[i].Name] {
			if !seen[child.Name] {
				seen[child.Name] = true
				out = append(out, child)
			}
		}
	}
	return out
}

func treeMovePending(tree []*agentsession.Session) bool {
	for _, s := range tree {
		if s.Moving != "" || (len(s.QueueReplaces) != 0 && s.InitialPromptState == "pending") {
			return true
		}
	}
	return false
}

// treeMoveKey ties a clear read and its retire condition to the replacements it saw.
func treeMoveKey(tree []*agentsession.Session) string {
	var owners []string
	for _, s := range tree {
		if len(s.QueueReplaces) != 0 {
			owners = append(owners, s.Name)
		}
	}
	sort.Strings(owners)
	return strings.Join(owners, ",")
}

func deliveryFirstTurn(rows []agentsession.Session, owner *agentsession.Session, launch string) *agentsession.QueueTurn {
	if owner != nil && owner.QueueTurn != nil {
		return owner.QueueTurn
	}
	for i := range rows {
		if rows[i].Name == launch {
			return rows[i].QueueTurn
		}
	}
	return nil
}

// deliveryRootStillMissing confirms an absent root before aborting. A move and removal of
// its source can leave a session list that started before the move with neither row.
func (r *QueueRunner) deliveryRootStillMissing(ctx context.Context, v *memoMemberView, d store.MemoDelivery) bool {
	read, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(read, v.res.RT)
	return err == nil && (!v.report || env.ReportsQueue()) && len(deliveryTree(env.Sessions, d.CurrentSession())) == 0
}

// hold ranks (store Held*): what is shown for a tree is the strongest reason found in it.
var memoHoldRank = map[string]int{"": 0, store.HeldUnknown: 1, store.HeldWakers: 2, store.HeldLimit: 3, store.HeldPerson: 4, store.HeldMachine: 5}

// sessionHold is why one session of a delivery's tree keeps the delivery open, "" when it does
// not (ADR 0137 section 6, the table). bgMax is 0 as the rule has always been: the reaper's
// background bound is about the workspace, not about a task.
func sessionHold(s agentsession.Session, now time.Time) string {
	why := ""
	switch act := agentsession.ActivityAt(s, now, 0); {
	case !s.Alive:
		// Stopped with the interaction carried: a person still has to answer.
		if s.Carried != "" {
			why = store.HeldPerson
		}
	case act == agentsession.ActivityMachineBusy || agentsession.BusyState(s.State):
		// A busy row whose progress has lapsed is not classed busy by the reaper, but it still
		// has its slot: the overdue retire, not the reading of one row, ends such a task.
		why = store.HeldMachine
	case act == agentsession.ActivityHumanWait:
		why = store.HeldPerson
	case act == agentsession.ActivityUnknown:
		why = store.HeldUnknown
	}
	// The launch prompt is not typed yet (a CLI install in the pane takes minutes): the session
	// reads idle and has done nothing, and closing on it would stop it mid-install.
	if s.Alive && s.InitialPromptState == "pending" {
		why = store.HeldMachine
	}
	// Started again with the question / plan / permission still unanswered: a person has to
	// act, until the card is answered, discarded or expired. A machine at work outranks it.
	if s.Alive && s.CarriedLive != "" && memoHoldRank[why] < memoHoldRank[store.HeldPerson] {
		why = store.HeldPerson
	}
	if why == "" {
		switch memoSessionLimit(s) {
		case agentsession.StateLimited:
			why = store.HeldLimit
		case agentsession.StateSpendLimit:
			why = store.HeldPerson
		}
	}
	if why == "" && s.Wakers != nil && (s.Wakers.Watches > 0 || s.Wakers.Timers > 0) {
		why = store.HeldWakers
	}
	if why == "" && s.WakersUnknown {
		why = store.HeldUnknown
	}
	return why
}

// sessionProgress reports whether the row shows work going on that is not a stale one: a busy
// row whose progress is fresh, or a background job younger than the progress bound. The keep-awake
// pin is a person's wish and not progress.
func sessionProgress(s agentsession.Session) bool {
	if !s.Alive {
		return false
	}
	if s.BackgroundBusy {
		return !agentsession.BackgroundLapsed(s, agentsession.BusyProgressLapse)
	}
	return agentsession.BusyState(s.State) && !agentsession.ProgressLapsed(s)
}

// memoSessionLimit reads confirmed provider evidence. A stopped window or spend limit can
// still hold a run before or without a booking. A spend limit needs the member to act.
func memoSessionLimit(s agentsession.Session) string {
	switch {
	case s.State == agentsession.StateSpendLimit || (!s.Alive && s.StoppedLimit == agentsession.StateSpendLimit):
		return agentsession.StateSpendLimit
	case s.State == agentsession.StateLimited || s.RateLimitResumeAt != "" || (!s.Alive && s.StoppedLimit == agentsession.StateLimited):
		return agentsession.StateLimited
	default:
		return ""
	}
}

// treeLimitKinds is the agent kinds of the sessions of a tree that wait for a usage limit
// (limited, or a booked resume), as ",a,b," or "". It is kept apart from the strongest hold of
// treeHold: a parent that waits for a limit while its child works is held by a machine, and the
// limit still has to stop a new session of that kind.
func treeLimitKinds(tree []*agentsession.Session) string {
	set := map[string]bool{}
	for _, s := range tree {
		if s.Archived || memoSessionLimit(*s) == "" {
			continue
		}
		set[agentkinds.InjectKind(s.Kind)] = true
	}
	if len(set) == 0 {
		return ""
	}
	kinds := make([]string, 0, len(set))
	for k := range set {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return "," + strings.Join(kinds, ",") + ","
}

// treeHold is the strongest hold in a tree, the session that has it, and whether any session of
// it shows progress. An archived session of the tree holds nothing.
func treeHold(tree []*agentsession.Session, now time.Time, awaitHandover bool) (why, session string, progress bool) {
	for _, s := range tree {
		if s.Archived {
			continue
		}
		if sessionProgress(*s) {
			progress = true
		}
		hold := sessionHold(*s, now)
		if awaitHandover && memoHoldRank[hold] < memoHoldRank[store.HeldPerson] && handoverNeedsAttention(s) {
			hold = store.HeldPerson
		}
		if memoHoldRank[hold] > memoHoldRank[why] {
			why, session = hold, s.Name
		}
	}
	return why, session, progress
}

// handoverNeedsAttention covers a recorded failure or uncertain send before any observed turn.
func handoverNeedsAttention(s *agentsession.Session) bool {
	return len(s.QueueReplaces) != 0 && s.LastTurnStartAt == "" &&
		(s.InitialPromptState == "failed" || s.InitialPromptState == "unknown")
}

// Bounds on what a delivery keeps of the watches behind a wakers hold: a run's reason names a
// few of them, and a source or id longer than this is not a name.
const (
	memoHeldDetailMax    = 5
	memoHeldDetailFieldN = 80
)

// memoHeldWakerDTO is one watch or timer behind a wakers hold, as the delivery keeps it and the
// Console shows it. Id and source only: never a watch's payload or subject.
type memoHeldWakerDTO struct {
	ID      string `json:"id"`
	Source  string `json:"source"`
	Builtin bool   `json:"builtin,omitempty"`
	Timer   bool   `json:"timer,omitempty"`
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// treeHeldDetail is the JSON the delivery keeps for a hold: the holders of the sessions of the
// tree that are held by wakers, only when wakers is the tree's strongest hold, "" otherwise (and
// for an Agent that lists none). Another hold outranking wakers must not leave a stale name behind.
func treeHeldDetail(tree []*agentsession.Session, why string, now time.Time) string {
	if why != store.HeldWakers {
		return ""
	}
	var out []memoHeldWakerDTO
collect:
	for _, s := range tree {
		if s.Archived || s.Wakers == nil || sessionHold(*s, now) != store.HeldWakers {
			continue
		}
		for _, h := range s.Wakers.Holders {
			if len(out) == memoHeldDetailMax {
				break collect
			}
			// A blank id is no name: it must not use up one of the few places.
			id := strings.TrimSpace(h.ID)
			if id == "" {
				continue
			}
			out = append(out, memoHeldWakerDTO{ID: clipRunes(id, memoHeldDetailFieldN), Source: clipRunes(strings.TrimSpace(h.Source), memoHeldDetailFieldN), Builtin: h.Builtin, Timer: h.Timer})
		}
	}
	if len(out) == 0 {
		return ""
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ""
	}
	return string(b)
}

// heldWakersOf reads a stored HeldDetail. Anything that does not parse (an old row, a newer
// shape) is no names.
func heldWakersOf(detail string) []memoHeldWakerDTO {
	out := []memoHeldWakerDTO{}
	if detail != "" {
		if err := json.Unmarshal([]byte(detail), &out); err != nil || out == nil {
			return []memoHeldWakerDTO{}
		}
	}
	return out
}

// memoChildGrace is how long a child's finished turn keeps its parent's run from closing: time
// for an idle parent to read the answer. Without it the run is closed and stopped about two
// ticks after the child's last turn, before a parent that waits for the child can act on it.
const memoChildGrace = 15 * time.Minute

// memoClockSkew is how far ahead of the Control Plane's clock a child's end may read and still
// count as just ended, up to memoClockSkew. A stamp further ahead is a bad clock, not an answer to wait for: left
// alone it would hold the run until the stamp's own time passed.
const memoClockSkew = time.Minute

// childAnswerUnread reports whether a live member of the tree has a child whose turn ended less
// than memoChildGrace ago and has not started a turn since. The Agent stamps an end to the
// second, so it stands for that whole second: only a parent start after it counts as later. An end
// that reads as in the future is clock skew or a turn that ended after the tick began, and counts
// as just ended. It reads only the Agent's turn
// times on the rows, so every Control Plane and every restart answers alike. Times that do not
// parse prove nothing: when in doubt, answer false.
func childAnswerUnread(tree []*agentsession.Session, now time.Time) bool {
	byName := map[string]*agentsession.Session{}
	for _, s := range tree {
		byName[s.Name] = s
	}
	for _, c := range tree {
		if c.Archived || c.Origin != "session" || c.LastTurnEndAt == "" {
			continue
		}
		end, err := time.Parse(time.RFC3339Nano, c.LastTurnEndAt)
		if err != nil || now.Sub(end) >= memoChildGrace || end.Sub(now) > memoClockSkew {
			continue
		}
		p := byName[c.OriginSession]
		if p == nil || p.Archived || !p.Alive {
			continue
		}
		if p.LastTurnStartAt != "" {
			if st, err := time.Parse(time.RFC3339Nano, p.LastTurnStartAt); err != nil || !st.Before(end.Add(time.Second)) {
				continue
			}
		}
		return true
	}
	return false
}

// memoPeerHoldBound is how long a peer message on its way to a member keeps the run from closing
// (#5270), counted from the later of the newest message's queue time and the member's last turn
// end as its row reports it (an explicit stop clears the turn record, so such a row counts from the
// queue time alone). A message is delivered seconds
// after its target can take it, which is when a turn ends; one still waiting this long after
// both cannot be delivered (the target is stopped, or refuses it again on every try), and
// without the bound it would keep the run open until the Agent's own 24-hour expiry.
const memoPeerHoldBound = 15 * time.Minute

// peerInTransit reports whether a peer message to s has not reached it yet and is within
// memoPeerHoldBound. Both times are the Agent's, read as childAnswerUnread reads them: one up to
// memoClockSkew ahead counts as now, one further ahead is a bad clock and starts no bound. A
// queue time that does not parse cannot be bounded and keeps nothing open.
func peerInTransit(s agentsession.Session, now time.Time) bool {
	p := s.PendingPeers
	if p == nil || p.Count <= 0 {
		return false
	}
	from, err := time.Parse(time.RFC3339Nano, p.NewestAt)
	if err != nil || from.Sub(now) > memoClockSkew {
		return false
	}
	if s.LastTurnEndAt != "" {
		if end, err := time.Parse(time.RFC3339Nano, s.LastTurnEndAt); err == nil && end.After(from) && end.Sub(now) <= memoClockSkew {
			from = end
		}
	}
	return now.Sub(from) < memoPeerHoldBound
}

// treePeerInTransit reports whether a peer message is on its way to a member of the tree
// (peerInTransit). An archived member receives nothing.
func treePeerInTransit(tree []*agentsession.Session, now time.Time) bool {
	for _, s := range tree {
		if !s.Archived && peerInTransit(*s, now) {
			return true
		}
	}
	return false
}

// staleRead reports whether more than r.staleReadMax has passed since the session list arrived, as when the
// tick waited behind a slow pass. When in doubt it answers true: one more tick costs nothing
// against closing a run that is working.
func (r *QueueRunner) staleRead(v *memoMemberView) bool {
	return !v.readDone.IsZero() && time.Since(v.readDone) > r.staleReadMax
}

// resetIdle writes the idle count 0 whatever this tick's copy of the delivery says (another
// Control Plane may have stored a 1 since), and on a context that outlives the settle pass's
// deadline: by the time a list is judged stale, that deadline has usually passed.
func (r *QueueRunner) resetIdle(ctx context.Context, d store.MemoDelivery) {
	wctx, cancel := memoProgressCtx(ctx)
	defer cancel()
	if _, err := r.cp.Store().MarkMemoDeliveryIdle(wctx, d.ID, 0); err != nil {
		log.Printf("memo queue: delivery %s: idle mark: %v", d.ID, err)
	}
}

// closeIfDoneReported is the rule for an Agent that reports. It keeps what it read with the
// delivery first, then closes the delivery when nothing has held it on two reads in a row.
func (r *QueueRunner) closeIfDoneReported(ctx context.Context, v *memoMemberView, d store.MemoDelivery, now time.Time) {
	// A list that is old must not count toward a close: the tick starts the count again and says
	// why in the log. A member of unknown state needs no check here: treeHold holds on it.
	if r.staleRead(v) {
		log.Printf("memo queue: delivery %s: skipped close tick: session list is stale", d.ID)
		r.resetIdle(ctx, d)
		return
	}
	tree := deliveryTree(v.live, d.CurrentSession())
	if len(tree) == 0 {
		if r.deliveryRootStillMissing(ctx, v, d) {
			log.Printf("memo queue: delivery %s: root session %q missing from the list, aborting", d.ID, d.CurrentSession())
			r.closeOpen(ctx, d, store.DeliveryAborted)
		} else {
			r.resetIdle(ctx, d)
		}
		return
	}
	if tree[0].Archived {
		r.closeOpen(ctx, d, store.DeliveryAborted)
		return
	}
	why, who, progress := treeHold(tree, now, d.OverdueAt == "")
	moveKey := treeMoveKey(tree)
	// Not a hold: no reason is kept, so a stopped workspace and the overdue retire behave as
	// they do for any idle tree. It only keeps this read from closing the delivery. A child's
	// unread answer and a peer message on its way to a member (#5270) are both such reads: kept
	// as a hold, a message would keep a stopped workspace's run open past its bound (only a live
	// read moves it) and turn the first read after an overdue person's answer into a retire.
	// A read that saw a message in transit also starts the count of clear reads again, so the
	// close needs two reads in a row without one: a single read cannot close the run when the
	// spool was not readable that once, nor when it caught the session's idle just before the
	// message landed and the spool just after.
	moving := treeMovePending(tree)
	root := tree[0]
	failed := !moving && root.LastTurnEndAt != "" && root.LastTurnEndReason == "turn-failed" &&
		(!root.Alive || root.State == agentsession.StateIdle)
	inTransit := why == "" && treePeerInTransit(tree, now)
	unread := why == "" && (childAnswerUnread(tree, now) || inTransit || moving)
	gen, numbered := v.gens[d.ID]
	if !numbered {
		// No number for this read (the delivery opened after the numbers were handed out, or the
		// database refused them): it cannot be ordered against another, so nothing is kept and
		// the count of reads with nothing held starts again.
		r.markIdle(ctx, d, 0)
		return
	}
	o := store.DeliveryObservation{Gen: gen, At: v.readAt, HeldBy: why, HeldSession: who, HeldDetail: treeHeldDetail(tree, why, now), Progress: progress,
		ProgressAt: store.DeliveryTS(now), LimitKinds: treeLimitKinds(tree), ActMark: v.actMark, ActIncarnation: v.actIncarnation, RunMoveKey: moveKey}
	// The turn the close is based on: the answer read is pinned to its end (readAnswer).
	if tree[0].Name != d.Session {
		o.RunSession = tree[0].Name
	}
	o.RootTurnEndAt = memoRootTurnEnd(tree[0])
	o.RootTurnStartAt = tree[0].LastTurnStartAt
	if t := deliveryFirstTurn(v.live, tree[0], d.Session); t != nil && t.EndedAt != "" {
		o.TurnOutcome, o.TurnMs, o.TurnEndedAt = t.Outcome, t.Ms, t.EndedAt
	}
	// A hand-back is decided from reads that need the Agent (its PRs), made before the lock and
	// only when this read may close the delivery: nothing holds it and the last one was clear.
	var dc *memoDeferCheck
	if !failed && d.DeferAt != "" && why == "" && !unread && d.Reported && d.HeldBy == "" && d.IdleTicks >= 1 && d.RunSession == o.RunSession && d.RunMoveKey == moveKey {
		dc = r.deferCheck(ctx, v, d, tree)
	}
	// Keeping the read, counting it, and closing on it are one transaction behind the membership
	// lock, and the count is worked out from the stored row: another Control Plane's newer read
	// that holds the delivery cannot be overwritten by a close made on this one's older copy.
	var fresh *store.MemoDelivery
	wctx, cancel := memoWriteCtx(ctx)
	err := r.cp.Store().MemoTx(wctx, d.MembershipID, func(tx store.MemoTxOps) error {
		ticks, kept, err := tx.ObserveDelivery(d.ID, o)
		if err == nil && (inTransit || moving) {
			ticks, err = 0, tx.SetDeliveryIdleTicks(d.ID, 0)
		}
		if err != nil || !kept {
			return err // closed meanwhile, or a later read is kept: that one decides
		}
		if failed {
			return memoCloseFailed(r.cp, tx, d.ID, root)
		}
		if why != "" {
			// The row as it is now, behind the lock: what an overdue retire decides on, not the
			// copy this tick began with.
			cur, ok, err := tx.GetDelivery(d.ID)
			if err == nil && ok && cur.State == store.DeliveryOpen && cur.HeldGen == o.Gen {
				fresh = &cur
			}
			return err
		}
		if ticks < 2 || unread {
			return nil
		}
		return memoCloseClean(tx, d.ID, dc)
	})
	cancel()
	if err != nil {
		log.Printf("memo queue: delivery %s: keep the report: %v", d.ID, err)
		return
	}
	if fresh != nil && !moving {
		fresh.OverdueAt = d.OverdueAt // set by this tick when the stored copy was written after it
		if d.OverdueAt == "" {
			return
		}
		r.retireOverdue(ctx, v, *fresh, progress, now)
	}
}

// memoCloseFailed frees the queue slot and keeps the session and delivered memos
// with the run. Partial tool work makes an automatic hand-back unsafe.
// Any work or wait in the tree stays with the live session for the member to pick up.
func memoCloseFailed(cp CP, tx store.MemoTxOps, id string, root *agentsession.Session) error {
	d, ok, err := tx.GetDelivery(id)
	if err != nil || !ok || d.State != store.DeliveryOpen {
		return err
	}
	now := time.Now()
	won, err := tx.MoveDelivery(id, store.DeliveryOpen, store.DeliveryClosed, "", store.DeliveryFailed, store.DeliveryTS(now))
	if err != nil || !won {
		return err
	}
	if d.DeferAt != "" {
		if err := tx.SetDeliveryDeferResult(id, store.DeferDroppedUnread, ""); err != nil {
			return err
		}
	}
	// Use the Agent's outbox identity so a later poll of the same failure can
	// still report to a bridge without creating a second Console notification.
	return tx.InsertNotification(cp.AgentNotice(d.MembershipID, AgentNotice{
		ID: "turn-failed:" + root.Name + ":" + root.LastTurnEndAt, Kind: "turn-failed",
		SessionName: root.Name, SessionKind: root.Kind, DisplayName: root.Display, At: now,
	}))
}

// closeIfDoneKept decides while the workspace is stopped, from the report last kept. A delivery
// last seen held stays open whatever the mirror shows: nothing was read that could change it.
// One last seen with nothing holding it may close from the mirror on a second tick if the
// mirror shows the same ownership and no running or carried session among the root and its
// moved descendants.
func (r *QueueRunner) closeIfDoneKept(ctx context.Context, v *memoMemberView, d store.MemoDelivery) {
	if d.HeldBy != "" {
		return
	}
	tree := deliveryTree(v.mirror, d.CurrentSession())
	if len(tree) == 0 || tree[0].Name != d.CurrentSession() || treeMoveKey(tree) != d.RunMoveKey || treeMovePending(tree) {
		// A mirror can predate either the launch or the report on a replacement.
		return
	}
	// A later mirror read can veto closing. Dispatch takes its hold from a kept Agent report.
	for i, row := range tree {
		if memoSessionLimit(*row) != "" || ((i == 0 || len(row.QueueReplaces) != 0) && (row.Alive || row.Carried != "")) {
			r.markIdle(ctx, d, 0)
			return
		}
	}
	r.tickKept(ctx, d)
}

// tickKept counts one tick on the mirror for a delivery last seen with nothing holding it, and
// closes it clean (retire recorded in the same transaction) on the second. Everything is read
// and written behind the membership lock, from the stored row: a report another Control Plane
// kept in the meantime that holds the delivery stops the close.
func (r *QueueRunner) tickKept(ctx context.Context, d store.MemoDelivery) {
	wctx, cancel := memoWriteCtx(ctx)
	defer cancel()
	err := r.cp.Store().MemoTx(wctx, d.MembershipID, func(tx store.MemoTxOps) error {
		cur, ok, err := tx.GetDelivery(d.ID)
		if err != nil || !ok || cur.State != store.DeliveryOpen || cur.HeldBy != "" || !cur.Reported || cur.HeldGen != d.HeldGen {
			return err
		}
		// The mirror can tell neither a later turn nor a PR: a delivery with a hand-back request
		// stays open until a running Agent reports (settleWake wakes the workspace for it).
		if cur.DeferAt != "" {
			return nil
		}
		if cur.IdleTicks < 1 {
			return tx.SetDeliveryIdleTicks(d.ID, 1)
		}
		ok, err = tx.MoveDelivery(d.ID, store.DeliveryOpen, store.DeliveryClosed, "", store.DeliveryClean, store.DeliveryTS(time.Now()))
		if err != nil || !ok {
			return err
		}
		return tx.SetDeliveryRetirePending(d.ID)
	})
	if err != nil {
		log.Printf("memo queue: delivery %s: tick on the mirror: %v", d.ID, err)
	}
}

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

// memberOrder groups ds by member into by, keeping each member's deliveries in list order, and
// returns the members in the order they first appear.
func memberOrder(ds []store.MemoDelivery, by map[string][]store.MemoDelivery) []string {
	var ids []string
	for _, d := range ds {
		if _, ok := by[d.MembershipID]; !ok {
			ids = append(ids, d.MembershipID)
		}
		by[d.MembershipID] = append(by[d.MembershipID], d)
	}
	return ids
}

// memoFairOrder remembers when a pass last tried each member, so that a pass which stops at its
// budget in the middle of the list resumes with the members it did not reach. A member is stamped
// before it is tried, the way a delivery is stamped before its first turn is read: a member that
// consumes the whole budget has still been tried, and goes behind the others next tick. Every
// tick tries at least the first member, so every member is tried within as many ticks as there
// are members. The zero value is ready; it is not safe for concurrent use.
type memoFairOrder struct {
	seq  uint64
	last map[string]uint64
}

// arrange returns ids, never tried first, then by how long ago they were tried, ties in the order
// given (the oldest delivery first). Members no longer listed are forgotten.
func (f *memoFairOrder) arrange(ids []string) []string {
	kept := make(map[string]uint64, len(ids))
	for _, id := range ids {
		kept[id] = f.last[id]
	}
	f.last = kept
	out := append([]string(nil), ids...)
	sort.SliceStable(out, func(i, j int) bool { return f.last[out[i]] < f.last[out[j]] })
	return out
}

// tried records that the pass is about to try id.
func (f *memoFairOrder) tried(id string) {
	f.seq++
	if f.last == nil {
		f.last = map[string]uint64{}
	}
	f.last[id] = f.seq
}

// collectClosedTurns copies the first turn of a session onto a delivery that closed before the
// turn showed: a session archived or stopped before the Agent recorded the end, and one whose
// turn ended after the close. The circuit breaker counts a delivery only once its first turn is
// recorded. A running workspace whose Agent reports is read (the cached list of the tick), for a
// day after the close; a session deleted before its turn was seen leaves nothing to read, and
// that delivery is never counted.
func (r *QueueRunner) collectClosedTurns(ctx context.Context, views map[string]*memoMemberView, now time.Time) {
	if ctx.Err() != nil {
		return
	}
	ds, err := r.cp.Store().ListClosedWithoutTurn(ctx, store.DeliveryTS(now.Add(-memoClosedTurnWindow)), memoClosedTurnsPerTick)
	if err != nil {
		log.Printf("memo queue: list closed deliveries without a turn: %v", err)
		return
	}
	for _, d := range ds {
		if ctx.Err() != nil {
			return
		}
		// Stamped before it is tried, and only the ones reached: a pass that runs out of budget
		// inside a slow workspace has still moved on past this delivery, so the next tick starts
		// with the ones not reached. Fifty that never fill cannot keep the rest from being read.
		sctx, cancel := memoProgressCtx(ctx)
		err := r.cp.Store().MarkTurnTried(sctx, []string{d.ID}, store.DeliveryTS(time.Now()))
		cancel()
		if err != nil {
			log.Printf("memo queue: delivery %s: stamp the first turn tried: %v", d.ID, err)
		}
		v := r.view(ctx, views, d.MembershipID)
		if v == nil || !v.liveOK || !v.report {
			continue
		}
		var owner *agentsession.Session
		if tree := deliveryTree(v.live, d.CurrentSession()); len(tree) != 0 {
			owner = tree[0]
		}
		if t := deliveryFirstTurn(v.live, owner, d.Session); t != nil && t.EndedAt != "" {
			wctx, wcancel := memoProgressCtx(ctx)
			_, err := r.cp.Store().RecordDeliveryFirstTurn(wctx, d.ID, t.Outcome, t.Ms, t.EndedAt)
			wcancel()
			if err != nil {
				log.Printf("memo queue: delivery %s: record the first turn: %v", d.ID, err)
			}
		}
	}
}

// The answer pass (issue #4876) reads the first line of the last answer of a closed delivery's
// root session from the Agent's transcript, once, as soon after the close as the workspace runs.
const (
	// memoAnswerBudget bounds the pass, apart from the others: a dependent of a run without a PR
	// waits on it.
	memoAnswerBudget = 15 * time.Second
	// memoAnswerWindow is how long after its close a delivery is still read for its answer, the
	// window memoafter.DeliveryState waits for it.
	memoAnswerWindow = memoafter.ClosedTurnWindow
	// memoAnswerEvery is the least time between two reads of one delivery's answer.
	memoAnswerEvery = 5 * time.Minute
	// memoAnswerStoreSlack is left of the window to store an answer whose last check never
	// answered.
	memoAnswerStoreSlack = 2 * time.Second
	// memoAnswerListPages is the pages of one list a tick goes through; memoAnswersPerTick bounds
	// the reads a tick makes, memoAnswersListed is a page of either of its two lists.
	memoAnswerListPages = 10
	// memoAnswerPage is the transcript lines asked for at a time, memoAnswerPages the pages read
	// back from the end before the read gives up for now: claude counts raw log lines, and
	// bookkeeping lines written after the last answer hold no turn.
	memoAnswerPage  = 200
	memoAnswerPages = 4
	// memoAnswerPageMin is the smallest page a read cut at memoAnswerReplyMax is asked again in:
	// the Agent's window takes no fewer lines.
	memoAnswerPageMin = 50
	// memoAnswerSlimPage and memoAnswerSlimPages are the same for the Agent's answer-turns route,
	// whose turns carry no tool bodies: a turn holds about 1 KiB of text at most, so the text of a
	// page of 1000 turns is up to about 5.9 MiB when every byte is escaped to 6, and the read goes
	// back 6000 lines where the plain route reaches 800. A reply that reaches memoAnswerReplyMax is
	// asked again with a smaller limit.
	memoAnswerSlimPage  = 1000
	memoAnswerSlimPages = 6
	// memoAnswerReplyMax bounds one page's reply: a page of tool output can be large.
	memoAnswerReplyMax = 8 << 20
)

// memoAnswerReply is the part of GET /sessions/{name}/messages the answer is read from.
//
// StepIndexed says firstLine is a source index (Turn.Idx) rather than a turn count; an Agent that
// predates the index format sends neither the index nor the key.
type memoAnswerReply struct {
	Name        string            `json:"name"`
	Messages    *[]memoafter.Turn `json:"messages"`
	Status      string            `json:"status"`
	FirstLine   *int              `json:"firstLine"`
	HasMore     bool              `json:"hasMore"`
	StepIndexed bool              `json:"stepIndexed"`
	// Turn is the session's latest turn, taken after the page's transcript was read. nil from an
	// Agent that predates it, and from /messages.
	Turn *struct {
		StartAt string `json:"startAt"`
		Sending bool   `json:"sending"`
	} `json:"turn"`
}

// collectAnswers reads the answers that are due: first those a pending message waits for, then
// the rest, which only the run history shows. A waited-for one is not stamped while its workspace
// is known to be stopped, so it is read as soon as the workspace runs (a dependent's wait wakes
// it, prWake). The waited-for list leaves out the members recorded as stopped whose runtime is
// stopped (memoLookUpStopped), and any other member whose row it left so from its next pages, so
// their rows cannot hide a running workspace's behind them. A member the look-up does not reach is
// left out only once its row is listed; when such members use up the pages or the budget, later
// ticks also go on from there (memoResume).
//
// Budgets: the query and the state look-ups of stopped members run first under
// memoStoppedLookupBudget, and the pass's own budget (memoAnswerBudget) starts after them. A
// background poll (watchStarts) learns which of those members start while the pass reads; the
// pass only takes its result and never waits for a look-up. A member seen running is read before
// the next row of any page, so the read bound is not spent on later rows first.
//
// Every other row is stamped when it is reached, read or not: an Agent that does not answer is
// tried again after memoAnswerEvery, and the rows behind it are reached meanwhile. A member the PR
// pass could not reach has its rows put off to the end of both lists, where it is resolved again
// (at most memoAnswerRetries members), so the retry costs the other rows nothing.
func (r *QueueRunner) collectAnswers(tick context.Context, views map[string]*memoMemberView, now time.Time) {
	read := 0
	since, before := store.DeliveryTS(now.Add(-memoAnswerWindow)), store.DeliveryTS(now.Add(-memoAnswerEvery))
	lctx, lcancel := context.WithTimeout(tick, memoStoppedLookupBudget)
	ms, err := r.cp.Store().ListAnswerStoppedMembers(lctx, since, before, true, memoAnswerListPages*memoAnswersListed)
	if err != nil {
		log.Printf("memo queue: list answers due of stopped members: %v", err)
	}
	stopped := r.memoLookUpStopped(lctx, ms)
	lcancel()
	ctx, cancel := context.WithTimeout(tick, memoAnswerBudget)
	defer cancel()
	watch := r.watchStarts(ctx, stopped)
	defer func() { r.retry = nil }()
	// readOf reads the rows of one member of one list, outside the pages.
	readOf := func(m string, waited, started bool) {
		ds, err := r.cp.Store().ListAnswersDue(ctx, since, before, waited, nil, nil, m, memoAnswersPerTick-read)
		if err != nil {
			log.Printf("memo queue: list answers due of %s: %v", m, err)
			return
		}
		r.readAnswersOf(ctx, views, ds, waited, &read, &memoExcept{}, now, started, nil, nil)
	}
	// started holds the waited-for rows of the members the poll saw running, merged into the
	// pages by the pages' own order.
	started := &memoStartedRows{
		watch:   watch,
		triedOf: func(d store.MemoDelivery) string { return d.AnswerTriedAt },
		fetch: func(m string) []store.MemoDelivery {
			if ctx.Err() != nil || read >= memoAnswersPerTick {
				return nil
			}
			if v, ok := views[m]; ok && (v == nil || !v.liveOK) {
				delete(views, m) // the tick's view is of the stopped workspace
			}
			ds, err := r.cp.Store().ListAnswersDue(ctx, since, before, true, nil, nil, m, memoAnswersPerTick-read)
			if err != nil {
				log.Printf("memo queue: list answers due of %s: %v", m, err)
			}
			return ds
		},
		read: func(ds []store.MemoDelivery) {
			r.readAnswersOf(ctx, views, ds, true, &read, &memoExcept{}, now, true, nil, nil)
		},
	}
	defer func() {
		watch.settle(ctx)
		started.before(nil)
	}()
	for _, waited := range []bool{true, false} {
		var walk memoWalk
		if waited {
			// Only the waited-for list leaves rows unstamped; the history list's rotate by stamp.
			walk.from = r.answerPlace.from()
		}
		after, listFailed := walk.from, false
		var except memoExcept
		var pre func(*store.MemoDelivery)
		if watch != nil {
			pre = started.before
			if waited {
				for _, m := range stopped {
					except.add(m)
				}
			} else {
				// Every waited-for row comes before the history rows.
				pre = func(*store.MemoDelivery) { started.before(nil) }
			}
		}
		for p := 0; p < memoAnswerListPages; p++ {
			if ctx.Err() != nil || read >= memoAnswersPerTick {
				break
			}
			ds, err := r.cp.Store().ListAnswersDue(ctx, since, before, waited, after, except.ids, "", memoAnswersListed)
			if err != nil {
				log.Printf("memo queue: list answers due: %v", err)
				listFailed = true
				break
			}
			all := r.readAnswersOf(ctx, views, ds, waited, &read, &except, now, false, pre, &walk)
			if all && len(ds) < memoAnswersListed {
				walk.ended = true
				break
			}
			if len(ds) > 0 {
				after = &ds[len(ds)-1]
			}
		}
		if waited {
			r.answerPlace.keep(walk, store.DeliveryTS(now), func(d store.MemoDelivery) string { return d.AnswerTriedAt })
		}
		if listFailed || ctx.Err() != nil || read >= memoAnswersPerTick {
			return
		}
	}
	// The members the PR pass could not reach, after the normal rows of both lists.
	for _, m := range r.retry.order() {
		started.before(nil)
		if ctx.Err() != nil || read >= memoAnswersPerTick {
			return
		}
		delete(r.prFailed, m)
		delete(views, m)
		rctx, rcancel := context.WithTimeout(ctx, memoAnswerRetryWait)
		r.viewWait(rctx, views, m, false)
		rcancel()
		for _, waited := range []bool{true, false} {
			if r.retry.has(m, waited) && read < memoAnswersPerTick {
				readOf(m, waited, false)
			}
		}
	}
}

// memoAnswersListed is a page of collectAnswers' lists, and memoAnswersPerTick the reads a tick
// makes. Variables only so a test can page and fill the reads with a handful of rows.
var (
	memoAnswersListed  = 200
	memoAnswersPerTick = 20
)

// memoExcept is a pass's list of members whose rows its next pages leave out, with a lookup.
type memoExcept struct {
	ids []string
	in  map[string]bool
}

func (e *memoExcept) add(membershipID string) {
	if e.in[membershipID] {
		return
	}
	if e.in == nil {
		e.in = map[string]bool{}
	}
	e.in[membershipID] = true
	e.ids = append(e.ids, membershipID)
}

// memoWalk is one tick's walk of a list.
type memoWalk struct {
	from    *store.MemoDelivery // the row it started past, nil for the head
	last    *store.MemoDelivery // the last row it got past
	skipped bool                // a row was left unstamped as unreadable
	ended   bool                // it reached the end of the list
}

// past records that the walk is done with d, and answers whether it is. A row the budget ran out on
// is not (it is walked again), unless it is the walk's first: a member whose Agent holds every call
// for the whole budget must not be where every tick stops.
func (w *memoWalk) past(ctx context.Context, d store.MemoDelivery) bool {
	if w == nil {
		return true
	}
	if ctx.Err() != nil && w.last != nil {
		return false
	}
	w.last = &d
	return true
}

// memoResume is where a pass's list goes on besides its head. Members the stopped look-up does not
// leave out (a workspace still recorded as running, past the look-up's bound or budget) are left
// out only as their rows are listed, and their rows stay unstamped: enough of them would take every
// page or the whole budget on every tick, and the rows behind would never be read. A walk from the
// head that left such a row and did not reach the end therefore starts a rotation: the ticks then
// alternate between the head and the place the rotation has got to, until the list ends. The head
// keeps being read at least every other tick, and the rows behind are reached whatever it holds.
// Process memory only: losing it costs one walk.
type memoResume struct {
	after *store.MemoDelivery // the place, nil when no rotation runs
	began string              // the stamp of the tick that began the rotation
	head  bool                // the next walk of a rotation is the head's turn
}

// from is the row this tick's walk starts past, nil for the head.
func (p *memoResume) from() *store.MemoDelivery {
	if p.head {
		return nil
	}
	return p.after
}

// keep settles the next tick's walk after w. stamp is the tick's own and tried reads the list's
// stamp column.
func (p *memoResume) keep(w memoWalk, stamp string, tried func(store.MemoDelivery) string) {
	p.head = w.from != nil
	switch {
	case w.ended:
		p.after = nil
	case w.from != nil:
		if w.last != nil { // else it got past nothing: the place stays
			p.after = w.last
			// Rows stamped since the rotation began sort behind all the others: passing one means
			// every row it set out to pass has been passed, however many are stamped behind it.
			if tried(*w.last) >= p.began {
				p.after = nil
			}
		}
	case p.after == nil && w.skipped && w.last != nil:
		p.after, p.began = w.last, stamp
	}
}

const (
	// memoAnswerRetries is how many such members a tick resolves again.
	memoAnswerRetries = 3
)

// Variables only so a test can shorten the waits a silent Agent makes a pass spend.
var (
	// memoStoppedLookupBudget bounds the look-up of a pass's members recorded as stopped (the query
	// and the runtime states together), outside the pass's read budget: what it does not reach is
	// listed in the pages like any other member.
	memoStoppedLookupBudget = 2 * time.Second
	// memoAnswerRetryWait bounds the answer pass's second resolution of a member the PR snapshot
	// pass could not reach: one whose Agent still does not answer costs no more.
	memoAnswerRetryWait = 3 * time.Second
)

// memoStartPollEvery is the pause between two rounds of the background poll for started members.
// A variable only so a test can shorten it.
var memoStartPollEvery = 250 * time.Millisecond

// memoRetrySet is the members the PR pass could not reach whose rows the answer pass put off, and
// for each the lists (waited-for or history) the rows came from.
type memoRetrySet struct {
	ids   []string
	lists map[string][2]bool // index 1 is the waited-for list
}

func retryIdx(waited bool) int {
	if waited {
		return 1
	}
	return 0
}

// add puts member's rows of a list off, unless the cap is reached by other members.
func (s *memoRetrySet) add(member string, waited bool) bool {
	if _, ok := s.lists[member]; !ok {
		if len(s.ids) >= memoAnswerRetries {
			return false
		}
		if s.lists == nil {
			s.lists = map[string][2]bool{}
		}
		s.ids = append(s.ids, member)
	}
	l := s.lists[member]
	l[retryIdx(waited)] = true
	s.lists[member] = l
	return true
}

func (s *memoRetrySet) order() []string {
	if s == nil {
		return nil
	}
	return s.ids
}

func (s *memoRetrySet) has(member string, waited bool) bool {
	return s != nil && s.lists[member][retryIdx(waited)]
}

// memoStartWatch is the members left out of a pass as stopped that a background poll has seen
// running.
type memoStartWatch struct {
	mu   sync.Mutex
	seen []string
	// first is closed when the poll has asked every member once.
	first chan struct{}
}

// memoStartFinalWait bounds how long the end of a pass waits for the poll's first round, when the
// pass was shorter than a round. Nothing is left to read behind that wait.
const memoStartFinalWait = 500 * time.Millisecond

// settle waits for the poll's first round, at most memoStartFinalWait, and ends with ctx.
func (w *memoStartWatch) settle(ctx context.Context) {
	if w == nil {
		return
	}
	t := time.NewTimer(memoStartFinalWait)
	defer t.Stop()
	select {
	case <-w.first:
	case <-ctx.Done():
	case <-t.C:
	}
}

func (w *memoStartWatch) take() []string {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.seen
	w.seen = nil
	return out
}

// memoStartPollParallel is how many members the poll asks at once: a state call that is slow
// holds one slot only.
const memoStartPollParallel = 4

// watchStarts polls the runtime state of stopped in the background until ctx ends or every member
// has been seen running, so the pass learns of a start without waiting on a look-up. Each member
// is asked again memoStartPollEvery after its own last answer, by up to memoStartPollParallel
// workers, so a slow state call holds one worker and one member only. It answers nil when stopped
// is empty.
func (r *QueueRunner) watchStarts(ctx context.Context, stopped []string) *memoStartWatch {
	if len(stopped) == 0 {
		return nil
	}
	every := memoStartPollEvery // read here: the goroutines must not touch the variable
	w := &memoStartWatch{first: make(chan struct{})}
	type entry struct {
		id     string
		due    time.Time
		busy   bool
		polled bool
	}
	var mu sync.Mutex
	entries := make([]*entry, len(stopped))
	for i, m := range stopped {
		entries[i] = &entry{id: m}
	}
	unpolled := len(entries)
	// pick answers the member due first that is not being asked, or how long to wait.
	pick := func() (*entry, time.Duration, bool) {
		mu.Lock()
		defer mu.Unlock()
		if len(entries) == 0 {
			return nil, 0, true
		}
		var best *entry
		wait := 10 * time.Millisecond // every member is being asked
		var soonest time.Duration
		now := time.Now()
		for _, e := range entries {
			if e.busy {
				continue
			}
			if d := e.due.Sub(now); d > 0 {
				if soonest == 0 || d < soonest {
					soonest = d
				}
				continue
			}
			if best == nil || e.due.Before(best.due) {
				best = e
			}
		}
		if best == nil && soonest > 0 {
			wait = soonest
		}
		if best != nil {
			best.busy = true
		}
		return best, wait, false
	}
	for i := 0; i < memoStartPollParallel; i++ {
		go func() {
			for ctx.Err() == nil {
				e, wait, done := pick()
				if done {
					return
				}
				if e == nil {
					select {
					case <-ctx.Done():
						return
					case <-time.After(wait):
					}
					continue
				}
				sctx, cancel := context.WithTimeout(ctx, memoStoppedLookupBudget)
				st := r.memoRuntimeState(sctx, e.id)
				cancel()
				mu.Lock()
				e.busy = false
				e.due = time.Now().Add(every)
				if st == "running" {
					for i, x := range entries {
						if x == e {
							entries = append(entries[:i], entries[i+1:]...)
							break
						}
					}
					// Published before the first round is reported done: a pass that waits for the
					// round (settle) must find the result when it takes.
					w.mu.Lock()
					w.seen = append(w.seen, e.id)
					w.mu.Unlock()
				}
				if !e.polled {
					e.polled = true
					if unpolled--; unpolled == 0 {
						close(w.first)
					}
				}
				mu.Unlock()
			}
		}()
	}
	return w
}

// memoStartedRows merges the rows of members a start was seen of into a pass's rows by the pass's
// order, (tried, closed_at, id): a started member's rows older than the next row go before it, and
// the newer ones wait, so they cannot push out the rows main would read first.
type memoStartedRows struct {
	watch   *memoStartWatch
	triedOf func(store.MemoDelivery) string
	fetch   func(member string) []store.MemoDelivery // a member's due rows, in order
	read    func([]store.MemoDelivery)
	pending []store.MemoDelivery
}

func (s *memoStartedRows) less(a, b store.MemoDelivery) bool {
	if ta, tb := s.triedOf(a), s.triedOf(b); ta != tb {
		return ta < tb
	}
	if a.ClosedAt != b.ClosedAt {
		return a.ClosedAt < b.ClosedAt
	}
	return a.ID < b.ID
}

// before takes the starts seen so far and reads the pending rows that come before next, or all of
// them when next is nil.
func (s *memoStartedRows) before(next *store.MemoDelivery) {
	if s == nil || s.watch == nil {
		return
	}
	if ms := s.watch.take(); len(ms) > 0 {
		for _, m := range ms {
			s.pending = append(s.pending, s.fetch(m)...)
		}
		sort.SliceStable(s.pending, func(i, j int) bool { return s.less(s.pending[i], s.pending[j]) })
	}
	n := len(s.pending)
	if next != nil {
		n = sort.Search(len(s.pending), func(i int) bool { return !s.less(s.pending[i], *next) })
	}
	if n == 0 {
		return
	}
	batch := s.pending[:n:n]
	s.pending = s.pending[n:]
	s.read(batch)
}

// memoLookUpStopped answers the members of ms (recorded as stopped) whose runtime is stopped now.
// Only the runtime is asked, never an Agent, and no view is kept: a record that is stale (the
// write after a start was lost) leaves its member to be read in its rows' order.
func (r *QueueRunner) memoLookUpStopped(ctx context.Context, ms []string) []string {
	var out []string
	for _, m := range ms {
		if ctx.Err() != nil {
			break
		}
		if r.memoRuntimeState(ctx, m) == "stopped" {
			out = append(out, m)
		}
	}
	return out
}

// memoRuntimeState is a member's workspace runtime state, "" when it cannot be told. It never
// queues behind a workspace build (resolveByMembershipNoWait), so no call is left waiting on a
// lock after ctx ends.
func (r *QueueRunner) memoRuntimeState(ctx context.Context, membershipID string) string {
	identityID, ok, err := r.cp.Store().IdentityIDForMembership(ctx, membershipID)
	if err != nil || !ok {
		return ""
	}
	res, aerr := r.cp.ResolveNoWait(ctx, identityID, membershipID)
	if aerr != nil {
		return ""
	}
	return res.RT.State(ctx)
}

// readAnswersOf reads the answers of one page of collectAnswers' list, adding to *read the reads
// made. pre, when set, runs before each row with that row (it reads the rows of members a start was seen of that come before it). A member
// the PR snapshot pass could not reach has its rows put off (memoRetrySet), as far as the cap
// allows; the others go on with the failed view. started is a member that was left out as stopped:
// its row is stamped only once its view can be read. walk, when set, records how far the rows were
// got through; false means the budget or the read bound ended them early.
func (r *QueueRunner) readAnswersOf(ctx context.Context, views map[string]*memoMemberView, ds []store.MemoDelivery, waited bool, read *int, except *memoExcept, now time.Time, started bool, pre func(*store.MemoDelivery), walk *memoWalk) bool {
	for _, d := range ds {
		if pre != nil {
			pre(&d)
		}
		if ctx.Err() != nil || *read >= memoAnswersPerTick {
			return false
		}
		afterSkip := walk != nil && walk.skipped
		skipped := r.readAnswerRow(ctx, views, d, waited, read, except, now, started, afterSkip)
		if walk != nil {
			walk.skipped = walk.skipped || skipped
		}
		if !walk.past(ctx, d) {
			return false
		}
	}
	return true
}

// readAnswerRow is readAnswersOf's work on one row. It answers whether the row was left unstamped as
// unreadable. afterSkip says the walk left such a row before this one.
func (r *QueueRunner) readAnswerRow(ctx context.Context, views map[string]*memoMemberView, d store.MemoDelivery, waited bool, read *int, except *memoExcept, now time.Time, started, afterSkip bool) bool {
	if except.in[d.MembershipID] {
		return false
	}
	if r.prFailed[d.MembershipID] && !started {
		if r.retry == nil {
			r.retry = &memoRetrySet{}
		}
		if r.retry.add(d.MembershipID, waited) {
			except.add(d.MembershipID)
			return false // read after the lists
		}
		delete(r.prFailed, d.MembershipID) // over the cap: the failed view, as the PR pass left it
	}
	v := r.view(ctx, views, d.MembershipID)
	if waited && v != nil && v.mirrorOK {
		except.add(d.MembershipID)
		return true // stopped: read at the start
	}
	if started && (v == nil || !v.liveOK) {
		return true // not readable yet: left unstamped for the next tick
	}
	// The budget cut its view off behind a row the walk left: not a try, and a rotation goes on to
	// it. With no such row no rotation may start, so it is stamped, or a silent Agent behind a new
	// row on every tick would never be.
	if afterSkip && ctx.Err() != nil && (v == nil || !v.liveOK) {
		return false
	}
	sctx, cancel := memoProgressCtx(ctx)
	err := r.cp.Store().MarkAnswerTried(sctx, d.ID, store.DeliveryTS(now))
	cancel()
	if err != nil {
		log.Printf("memo queue: delivery %s: stamp the answer tried: %v", d.ID, err)
	}
	if v != nil && v.liveOK {
		*read++
		r.readAnswer(ctx, v, d)
	}
	return false
}

// readAnswer reads the delivery's root session for its last answer and keeps it. unknown is kept
// when the run's answer can no longer be told: its kind keeps no transcript, a person took the
// session over (a turn started after the close, so the end of the transcript is no longer the
// run's; a retire answered released alone does not say so, as keys typed without a send count for
// it), the run's last response ended without an answer, or the whole transcript holds none. Anything else decides nothing and the read is made again
// until the window ends: no answer of the Agent's transcript (a 404 included: a session archived
// after the close is not in the list and its transcript may still be read), a session working
// again, a transcript read empty, or an answer further back than the pages read.
//
// When the read a clean close was based on saw the root session's last turn end, the read is
// pinned to that end (memoAnswerPin): the list's turn start is compared with it on
// the Agent's one clock, and the answer is read from the turns before the first user turn stamped
// at or after it, from pages read back until a user turn is seen before the answer
// (memoafter.PinnedAnswer). A person who resumes the session between the list read and the
// transcript read, or resumes and then archives it (no row to compare), is not read as the run. A
// transcript read back to its first line that holds no answer before the pin keeps unknown.
func (r *QueueRunner) readAnswer(ctx context.Context, v *memoMemberView, d store.MemoDelivery) {
	var row *agentsession.Session
	for i := range v.live {
		if v.live[i].Name == d.CurrentSession() {
			row = &v.live[i]
			break
		}
	}
	pin, pinned := memoAnswerPin(d)
	turnAfter := func(start string) bool {
		if pinned {
			st, err := time.Parse(time.RFC3339Nano, start)
			return err == nil && !st.Before(pin.End)
		}
		if later, known := memoTurnSinceClose(d, start); known {
			return later
		}
		return memoTurnAfterClose(start, d.ClosedAt)
	}
	if row != nil && turnAfter(row.LastTurnStartAt) {
		r.keepAnswer(ctx, d, "", store.AnswerUnknown)
		return
	}
	before := ""
	sawTurn := false
	var read []memoafter.Turn // pinned: the pages read so far, oldest first
	// The slim route first; an Agent without it (a plain 404 with no error code) is read through
	// /messages, as before.
	slim := true
	// The boundary format of the read's first page. An Agent upgraded or rolled back between two
	// pages answers a before in the other format: a count read as an index skips the turns
	// between the two on a sparse transcript, and the read could keep an older answer, or none,
	// as the run's. Such a read drops what it has and starts again from the tail, once: the next
	// read comes memoAnswerEvery later and can fall past the window, so giving up would leave the
	// answer of a read close to the window's end unkept. A second change decides nothing. The
	// read again keeps nothing unless its tail ends on the turn the first tail ended on, and the
	// session's latest turn start, read again after it (GET /status), passes the check the list's
	// row passed above: that check was made before the first tail, and a person's turn that ended
	// in between would otherwise be read as the run. A kind whose turns all look alike (agy's
	// carry no time or id) passes the first test and not the second. A status read with no start
	// (an Agent that predates the key) is made again on the list, and a read again that finds no
	// start keeps nothing, unless the session is listed neither then nor at the top: an archived
	// session, whose read has no turn start to check at all.
	var indexed *bool
	restarted := false
	var tailEnd *memoafter.Turn // the last turn of the read's first tail
	//
	// A read whose turns carry no time (agy, cursor) is checked the same way, pinned or not: a
	// person's turn that began and ended between the list and the transcript is cut by no stamp.
	// There a session with no turn start anywhere passes, as it does at the top. A send still under
	// way has not written its turn's start yet, so nothing is decided until it has.
	//
	// An Agent whose reply carries the latest turn (memoAnswerReply.Turn) answers the check with the
	// tail itself, for every read without a pin as well: no second request can fail or fall past
	// the window. Only the tail's counts: a turn that started after it is in no page read.
	untimed := false
	var turn *memoAnswerReply
	keep := func(head, class string) {
		carried := turn != nil && turn.Turn != nil
		if restarted || untimed || (carried && !pinned) {
			// A read that needs no read again is kept without this check's answer when none
			// comes (below), so the check must not outlast the window.
			cctx := ctx
			if closed, err := time.Parse(time.RFC3339Nano, d.ClosedAt); err == nil && !restarted && !pinned {
				var cancel context.CancelFunc
				cctx, cancel = context.WithDeadline(ctx, closed.Add(memoAnswerWindow-memoAnswerStoreSlack))
				defer cancel()
			}
			var start string
			var sending, ok bool
			if carried {
				start, sending, ok = turn.Turn.StartAt, turn.Turn.Sending, true
			} else {
				start, sending, ok = r.askTurnStart(cctx, v.res, d.CurrentSession())
			}
			if ok && sending {
				return
			}
			if ok && start == "" && (!carried || restarted) {
				// An Agent from before /status carried the start (a rollback in between): the
				// session list has carried it longer, so it is read again from there.
				var listed bool
				start, listed, ok = r.listedTurnStart(cctx, v.res, d.CurrentSession())
				if ok && !listed && row == nil {
					// Not listed now nor at the top (an archived session): the read began with no
					// turn start to check, and keeps the answer as it would have without the
					// read again.
					r.keepAnswer(ctx, d, head, class)
					return
				}
			}
			if !ok && !restarted && !pinned {
				// A send cannot be ruled out, but one failed read must not lose the answer of
				// a read close to the window's end: keep it, as without the check.
				r.keepAnswer(ctx, d, head, class)
				return
			}
			// No start is no proof here, unlike the list's empty one at the top: the run's own
			// turn wrote one.
			if !ok || (start == "" && restarted) {
				return
			}
			// The pin alone passes a turn typed just before the close's read and seen only after
			// it. Such a turn of a kind with times is cut by its stamps instead.
			later, _ := memoTurnSinceClose(d, start)
			if turnAfter(start) || later {
				head, class = "", store.AnswerUnknown
			}
		}
		r.keepAnswer(ctx, d, head, class)
	}
	pageSize, maxPages := memoAnswerSlimPage, memoAnswerSlimPages
	limit := pageSize
	for page := 0; page < maxPages; page++ {
		route := "messages"
		if slim {
			route = "answer-turns"
		}
		status, body, ok := r.askTranscript(ctx, v.res, route, d.CurrentSession(), before, limit)
		if !ok {
			return
		}
		switch {
		case status == http.StatusOK:
		case slim && page == 0 && status == http.StatusNotFound && agentsession.ErrCode(body) == "":
			slim, pageSize, maxPages = false, memoAnswerPage, memoAnswerPages
			limit = pageSize
			page--
			continue
		case status == http.StatusBadRequest && agentsession.ErrCode(body) == "unsupported_kind" && row != nil:
			r.keepAnswer(ctx, d, "", store.AnswerUnknown)
			return
		default:
			return
		}
		if len(body) >= memoAnswerReplyMax && limit > memoAnswerPageMin {
			// Cut at the bound (a page of large edits): the same place again, in a smaller page.
			// Only this page shrinks: the next one is asked at full size again.
			limit = max(limit/4, memoAnswerPageMin)
			page--
			continue
		}
		limit = pageSize
		var reply memoAnswerReply
		if json.Unmarshal(body, &reply) != nil || reply.Messages == nil || reply.Name != d.CurrentSession() {
			return // a cut answer, or one about another session, decides nothing
		}
		if reply.Status != agentsession.StateIdle && reply.Status != "stopped" {
			// Working again: what it says mid-turn is not what the run ended with. Checked before
			// the format, so a session working again ends the read rather than having it read again.
			return
		}
		if indexed == nil {
			indexed = &reply.StepIndexed
			var end *memoafter.Turn
			if n := len(*reply.Messages); n > 0 {
				end = &(*reply.Messages)[n-1]
			}
			if restarted && !reflect.DeepEqual(end, tailEnd) {
				return
			}
			tailEnd, turn = end, &reply
		} else if *indexed != reply.StepIndexed {
			if restarted {
				return
			}
			restarted = true
			before, sawTurn, read, indexed, untimed = "", false, nil, nil, false
			page = -1 // a full set of pages from the tail; the route falls back again if it must
			continue
		}
		untimed = untimed || memoafter.Untimed(*reply.Messages)
		atStart := !reply.HasMore || reply.FirstLine == nil || *reply.FirstLine <= 0
		text, found := memoafter.LastAnswer(*reply.Messages)
		if pinned {
			read = append(append([]memoafter.Turn{}, *reply.Messages...), read...)
			text, found = memoafter.PinnedAnswer(read, pin, atStart)
		}
		if found {
			keep(memoafter.ClassifyAnswer(text))
			return
		}
		sawTurn = sawTurn || len(*reply.Messages) > 0
		if !reply.HasMore || reply.FirstLine == nil || *reply.FirstLine <= 0 {
			if sawTurn {
				keep("", store.AnswerUnknown)
			}
			return
		}
		before = strconv.Itoa(*reply.FirstLine)
	}
	if pinned {
		// Every page is read and none holds an input. On a kind that records no times that would
		// leave a very long run without an answer, though no input could have told more.
		if text, found := memoafter.UntimedAnswer(read); found {
			keep(memoafter.ClassifyAnswer(text))
		}
	}
}

// memoAnswerPinKinds are the kinds whose lastTurnEndAt is the end the kind itself told (a hook, or
// the managed driver's turn completion: lcpp is managed only).
var memoAnswerPinKinds = map[string]bool{"claude": true, "codex": true, "opencode": true, "muse": true, "lcpp": true}

// memoRootTurnEnd is where the root session's last turn had ended by this read, "" when nothing
// says so for certain: the answer is then read without the pin. The Agent reads the end of the
// kinds not in memoAnswerPinKinds off a poll of their state, and an idle left over from the turn
// before can be stamped as the end of a turn that has not yet taken its input: pinned to it, the
// read would drop the run's own input and answer. So their lastTurnEndAt is never used; the Agent
// sends turnEndReadAt when it knows the end is that turn's.
func memoRootTurnEnd(root *agentsession.Session) string {
	if memoAnswerPinKinds[root.Kind] {
		return root.LastTurnEndAt
	}
	return root.TurnEndReadAt
}

// memoAnswerPin is where a delivery's answer read takes the run to end (memoafter.NewPin): the end
// of the root session's turn the close's read saw. false when that read saw
// none, the stamp does not parse, the read the close was based on is not the one that wrote it,
// or the close was not made on a read (only a clean close, with or without a hand-back, is: a
// person's end from the run history comes at any time, by this Control Plane or an older one).
func memoAnswerPin(d store.MemoDelivery) (memoafter.Pin, bool) {
	if d.CloseTurnGen == 0 || d.CloseTurnGen != d.HeldGen ||
		(d.Outcome != store.DeliveryClean && d.Outcome != store.DeliveryDeferred) {
		return memoafter.Pin{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, d.CloseTurnEndAt)
	return memoafter.NewPin(t), err == nil
}

// memoTurnSinceClose reports whether start is another turn's than the latest one the read a clean
// close was based on saw: both are the Agent's own stamps of the same record, so a turn that began
// right after that read is told too, ahead of the close's own write. known is false when that read
// saw no start, or the close was not made on it (memoAnswerPin).
func memoTurnSinceClose(d store.MemoDelivery, start string) (later, known bool) {
	if d.CloseStartGen == 0 || d.CloseStartGen != d.HeldGen ||
		(d.Outcome != store.DeliveryClean && d.Outcome != store.DeliveryDeferred) {
		return false, false
	}
	seen, err := time.Parse(time.RFC3339Nano, d.CloseTurnStartAt)
	if err != nil {
		return false, false
	}
	st, err := time.Parse(time.RFC3339Nano, start)
	return err == nil && !st.Equal(seen), true
}

// memoTurnAfterClose reports whether the session's latest turn (the Agent's clock) started after
// closedAt: the delivery's close (this Control Plane's clock), or the pinned turn end (the
// Agent's). The close comes at least a tick after the run's last turn, so a small skew between the
// clocks does not read the run's own turn as a later one. A stamp that does not parse proves
// nothing.
func memoTurnAfterClose(turnStart, closedAt string) bool {
	t, err := time.Parse(time.RFC3339Nano, turnStart)
	if err != nil {
		return false
	}
	c, err := time.Parse(time.RFC3339Nano, closedAt)
	return err == nil && t.After(c)
}

// askTranscript asks the Agent's route (messages, or the slim answer-turns) for one page of limit lines of a session's transcript: the tail,
// or the page that ends at before. ok is false when no answer came.
func (r *QueueRunner) askTranscript(ctx context.Context, res *Workspace, route, session, before string, limit int) (int, []byte, bool) {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	q := url.Values{"since": {"0"}, "limit": {strconv.Itoa(limit)}}
	if before == "" {
		q.Set("tail", "1")
	} else {
		q.Set("before", before)
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, res.RT.Endpoint()+"/sessions/"+url.PathEscape(session)+"/"+route+"?"+q.Encode(), nil)
	if err != nil {
		return 0, nil, false
	}
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := r.cp.AgentClient().Do(req)
	if err != nil {
		return 0, nil, false
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, memoAnswerReplyMax))
	if err != nil {
		return 0, nil, false
	}
	return resp.StatusCode, body, true
}

// askTurnStart reads the latest turn start of a session off the Agent's GET /sessions/{name}/status,
// "" when the Agent sends none (one that predates the key, or a session with no turn seen). sending
// says a Terminal send is under way, whose turn start is not written yet (false from an Agent that
// predates the key). ok is false when no answer came.
func (r *QueueRunner) askTurnStart(ctx context.Context, res *Workspace, session string) (start string, sending, ok bool) {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, res.RT.Endpoint()+"/sessions/"+url.PathEscape(session)+"/status", nil)
	if err != nil {
		return "", false, false
	}
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := r.cp.AgentClient().Do(req)
	if err != nil {
		return "", false, false
	}
	defer resp.Body.Close()
	var st struct {
		LastTurnStartAt string `json:"lastTurnStartAt"`
		Sending         bool   `json:"sending"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&st) != nil {
		return "", false, false
	}
	return st.LastTurnStartAt, st.Sending, true
}

// listedTurnStart is the latest turn start of a session as the Agent's session list gives it, for
// an Agent whose /status carries none. listed is false when the list holds no row for the session
// (an archived one is not listed); ok is false when the list did not answer.
func (r *QueueRunner) listedTurnStart(ctx context.Context, res *Workspace, session string) (start string, listed, ok bool) {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	if err != nil {
		return "", false, false
	}
	for _, s := range env.Sessions {
		if s.Name == session {
			return s.LastTurnStartAt, true, true
		}
	}
	return "", false, true
}

// keepAnswer records a read's answer, only while the delivery is still inside the window: an
// answer read after it ended would contradict a dependent already held for the lack of one.
func (r *QueueRunner) keepAnswer(ctx context.Context, d store.MemoDelivery, head, class string) {
	wctx, cancel := memoProgressCtx(ctx)
	defer cancel()
	since := store.DeliveryTS(time.Now().Add(-memoAnswerWindow))
	if _, err := r.cp.Store().RecordAnswer(wctx, d.ID, head, class, since, memoAnswerWindow); err != nil {
		log.Printf("memo queue: delivery %s: keep the answer: %v", d.ID, err)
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

func (r *QueueRunner) markIdle(ctx context.Context, d store.MemoDelivery, ticks int) {
	if d.IdleTicks == ticks {
		return
	}
	wctx, cancel := memoWriteCtx(ctx)
	defer cancel()
	if _, err := r.cp.Store().MarkMemoDeliveryIdle(wctx, d.ID, ticks); err != nil {
		log.Printf("memo queue: delivery %s: idle mark: %v", d.ID, err)
	}
}

// --- The settles: each a conditional write on the delivery's state ---------------------------

// memoWriteCtx is the context of a delivery write. A caller's deadline (the settle pass's) is
// kept: a write that waits on another Control Plane's membership lock must not hold the tick,
// and every schedule behind it, past its budget. A caller without one (a send, whose outcome
// has to be recorded even if the tick is cancelled) gets memoDeliveryWriteWait. Either way a
// write that does not finish decides nothing, and the next tick reconciles from the state.
func memoWriteCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(context.WithoutCancel(ctx), memoDeliveryWriteWait)
}

// memoProgressCtx is the context of a write that records progress the next tick builds on: a
// retire the Agent confirmed, a first turn read, a delivery stamped as tried. The work it records
// has been done (or begun), so a settle pass whose budget ran out meanwhile must not lose it, or the
// same work is repeated first on every tick and starves what is behind it. It does not inherit the
// pass's deadline. Writes that decide something keep memoWriteCtx.
func memoProgressCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), memoDeliveryWriteWait)
}

// memoDeliveryMove moves a delivery and, only when that write won, applies then to its
// messages, in one MemoTx. It reports whether the move won.
func memoDeliveryMove(ctx context.Context, st store.MemoStore, d store.MemoDelivery, from, to, session, outcome string,
	then func(tx store.MemoTxOps, at string) error) (bool, error) {
	won := false
	wctx, cancel := memoWriteCtx(ctx)
	defer cancel()
	err := st.MemoTx(wctx, d.MembershipID, func(tx store.MemoTxOps) error {
		at := store.DeliveryTS(time.Now())
		ok, err := tx.MoveDelivery(d.ID, from, to, session, outcome, at)
		if err != nil || !ok {
			return err
		}
		won = true
		if then != nil {
			return then(tx, at)
		}
		return nil
	})
	return won && err == nil, err
}

// closeNotSent closes a delivery that provably sent nothing: its messages return to pending.
func (r *QueueRunner) closeNotSent(ctx context.Context, d store.MemoDelivery, from string) {
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, from, store.DeliveryClosed, "", store.DeliveryNotSent,
		func(tx store.MemoTxOps, _ string) error { return tx.ReturnDeliveryMessages(d.ID) }); err != nil {
		log.Printf("memo queue: delivery %s: close as not sent: %v", d.ID, err)
	}
}

// memoHeldCreateRefused is memo.held_reason's reason for a message whose run the Agent refused to
// start because its repository does not match or its recipe was refused twice (closeRefused).
const memoHeldCreateRefused = "create_refused"

// memoRefusalMessageMax bounds the Agent's error message kept with a refusal.
const memoRefusalMessageMax = 300

// memoRecipeRefusalCodes are the Agent's 400 codes (sessionx create, agentroutes) about the run's
// recipe. Any other 400 after the key was taken (bad_dir for a working copy being cloned again,
// driver_unsupported from an Agent not updated yet) is not kept and takes the plain not-sent path.
// The Agent keeps the same codes with a refused key (sessionx keptRefusalCodes): keep them in step.
var memoRecipeRefusalCodes = map[string]bool{
	"bad_model":                      true,
	"model_hidden":                   true,
	agentroutes.CodeBadRoute:         true,
	agentroutes.CodeRouteUnsupported: true,
	"route_model_mismatch":           true,
}

// queueCreateRefusal reads the recipe and origin errors an Agent may keep under a delivery's key.
func queueCreateRefusal(status int, body []byte) *store.DeliveryRefusal {
	if status != http.StatusBadRequest && status != http.StatusConflict {
		return nil
	}
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil {
		return nil
	}
	return queueRefusal(status, e.Error.Code, e.Error.Message)
}

// queueRefusal keeps only errors whose messages are safe to show in the queue history.
func queueRefusal(status int, code, message string) *store.DeliveryRefusal {
	if !(status == http.StatusBadRequest && memoRecipeRefusalCodes[code]) &&
		!(status == http.StatusConflict && (code == "origin_changed" || code == "origin_rewritten")) {
		return nil
	}
	return &store.DeliveryRefusal{Status: status, Code: code,
		Message: clipRunes(strings.TrimSpace(message), memoRefusalMessageMax)}
}

// abandonedCreateRefusal reads the refusal in a not_created abandon answer: what the Agent
// answered a create whose answer this Control Plane lost (a restart before it was written down).
// The recipe comes from the answer too, as the create named it: the category's settings may have
// changed since. Nil when the Agent did not keep a refusal.
func abandonedCreateRefusal(body []byte) *store.DeliveryRefusal {
	var e struct {
		Refused *struct {
			Status  int    `json:"status"`
			Code    string `json:"code"`
			Message string `json:"message"`
			Kind    string `json:"kind"`
			Model   string `json:"model"`
			Effort  string `json:"effort"`
			Route   string `json:"route"`
		} `json:"refused"`
	}
	if json.Unmarshal(body, &e) != nil || e.Refused == nil {
		return nil
	}
	ref := queueRefusal(e.Refused.Status, e.Refused.Code, e.Refused.Message)
	if ref != nil {
		ref.Recipe = memoRefusalRecipe(e.Refused.Kind, e.Refused.Model, e.Refused.Effort, e.Refused.Route)
	}
	return ref
}

// memoRefusalRecipe is the effective recipe a delivery's create is sent with, as a refusal keeps it.
func memoRefusalRecipe(kind, model, effort, route string) string {
	return strings.Join([]string{agentkinds.InjectKind(kind), model, effort, route}, "|")
}

// refusedBefore says whether message id was refused already under its current release: the
// message's last delivery before d, among the queue's recent ones, was refused with the same code
// and the same effective recipe, after the message was last approved. A run in between (one that
// started, or failed for another reason), a person's new approval, or a change of the message's or
// the category's recipe starts the count again. recent comes from RecentQueueDeliveries, newest
// first, held refusals left out.
func refusedBefore(recent []store.MemoDelivery, d store.MemoDelivery, id string, ref store.DeliveryRefusal, releasedAt string) bool {
	// A close is stamped to the microsecond (store.DeliveryTS), a release to the nanosecond.
	released, _ := time.Parse(time.RFC3339Nano, releasedAt)
	released = released.Truncate(time.Microsecond)
	for _, p := range recent {
		if p.ID == d.ID || !slices.Contains(p.MessageIDs, id) {
			continue
		}
		prev := store.ParseDeliveryRefusal(p.Refusal)
		if prev == nil || prev.Code != ref.Code || prev.Recipe != ref.Recipe {
			return false
		}
		closed, err := time.Parse(time.RFC3339Nano, p.ClosedAt)
		return err == nil && !closed.Before(released)
	}
	return false
}

// closeRefused closes as not sent a delivery whose create the Agent refused, and keeps the
// refusal with it. A message whose origin fails the check is held immediately. A recipe refused
// for the first time under its current approval
// and recipe goes back to pending under the back-off, as on any not-sent close: an answer from a
// catalogue that was not complete yet (an OpenCode daemon still starting, a Codex list that could
// not be read) passes on the next try. A message refused the same way again is held for the member
// with the Agent's reason: returned to pending, it would be refused on every fire. A delivery that
// held all of its messages leaves the back-off, which would otherwise stop every other message of
// the queue behind them. ref names the recipe the create was sent with.
func (r *QueueRunner) closeRefused(ctx context.Context, d store.MemoDelivery, ref store.DeliveryRefusal) {
	r.closeCreateRefusal(ctx, d, store.DeliverySending, ref)
}

func (r *QueueRunner) closeCreateRefusal(ctx context.Context, d store.MemoDelivery, from string, ref store.DeliveryRefusal) {
	held, _ := json.Marshal(memoafter.HeldReason{Reason: memoHeldCreateRefused, At: store.DeliveryTS(time.Now()),
		Code: ref.Code, Message: ref.Message})
	then := func(tx store.MemoTxOps, _ string) error {
		if ref.Status == http.StatusConflict {
			// An origin mismatch or incompatible Agent needs a member's intervention.
			ref.Held = d.MessageIDs
		} else {
			recent, err := tx.RecentQueueDeliveries(d.QueueID, memoRefusalLookback)
			if err != nil {
				return err
			}
			ref.Held = nil
			for _, id := range d.MessageIDs {
				m, ok, err := tx.GetMemo(id)
				if err != nil {
					return err
				}
				if ok && m.State == store.MemoStateClaimed && m.DeliveryID == d.ID && refusedBefore(recent, d, id, ref, m.ReleasedAt) {
					ref.Held = append(ref.Held, id)
				}
			}
		}
		raw, _ := json.Marshal(ref)
		all := len(ref.Held) > 0 && len(ref.Held) == len(d.MessageIDs)
		if err := tx.SetDeliveryRefusal(d.ID, string(raw), all); err != nil {
			return err
		}
		if err := tx.HoldDeliveryMessages(d.ID, ref.Held, string(held)); err != nil {
			return err
		}
		if all {
			return nil
		}
		return tx.ReturnDeliveryMessages(d.ID)
	}
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, from, store.DeliveryClosed, "", store.DeliveryNotSent, then); err != nil {
		log.Printf("memo queue: delivery %s: close as refused: %v", d.ID, err)
	}
}

// memoRefusalLookback is how many of the queue's newest deliveries closeRefused looks through for
// the retried refusal. One further back only means one more retry under the back-off.
const memoRefusalLookback = 8

// closeUnknown closes a delivery whose create may or may not have happened and whose session
// cannot be found: its messages become unconfirmed, shown to the person and never fired again
// by themselves. A duplicate would do the work twice.
func (r *QueueRunner) closeUnknown(ctx context.Context, d store.MemoDelivery) {
	won, err := memoDeliveryMove(ctx, r.cp.Store(), d, store.DeliverySending, store.DeliveryClosed, "", store.DeliveryUnknown,
		func(tx store.MemoTxOps, _ string) error { return tx.UnconfirmDeliveryMessages(d.ID) })
	if err != nil {
		log.Printf("memo queue: delivery %s: close as unknown: %v", d.ID, err)
		return
	}
	if won {
		// The messages are shown to the person and never fired again by themselves: tell them
		// once. A close that lost the write to another Control Plane is told by that one.
		r.notifyQueue(ctx, d, "memo-delivery-unconfirmed", "memo-unconfirmed-"+d.ID, map[string]any{"messages": len(d.MessageIDs)})
	}
}

// open records the session a sending delivery created: its messages are delivered.
func (r *QueueRunner) open(ctx context.Context, d store.MemoDelivery, session string) {
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, store.DeliverySending, store.DeliveryOpen, session, "",
		func(tx store.MemoTxOps, at string) error { return tx.DeliverDeliveryMessages(d.ID, at) }); err != nil {
		log.Printf("memo queue: delivery %s: open with %s: %v", d.ID, session, err)
	}
}

func (r *QueueRunner) closeOpen(ctx context.Context, d store.MemoDelivery, outcome string) {
	// A close made without a report (an older Agent, or a session gone) is not based on the last
	// kept read: the answer read is not pinned to it. A clean one cannot apply a hand-back either:
	// it says so.
	then := func(tx store.MemoTxOps, _ string) error {
		if err := tx.ForgetDeliveryCloseTurn(d.ID); err != nil {
			return err
		}
		if outcome == store.DeliveryClean && d.DeferAt != "" {
			return tx.SetDeliveryDeferResult(d.ID, store.DeferDroppedUnread, "")
		}
		return nil
	}
	if _, err := memoDeliveryMove(ctx, r.cp.Store(), d, store.DeliveryOpen, store.DeliveryClosed, "", outcome, then); err != nil {
		log.Printf("memo queue: delivery %s: close: %v", d.ID, err)
	}
}

// --- Send -------------------------------------------------------------------------------------

// memoSendPlan is what a claimed delivery sends: the queue, its category and the messages.
type memoSendPlan struct {
	q store.MemoQueue
	// base is the category's own settings, q with the batch's recipe laid over them.
	base     store.MemoQueue
	c        store.MemoCategory
	messages []store.Memo
}

// Send runs one claimed delivery: wake and wait as a schedule does, reserve the durable key,
// move the delivery to sending, create the session. Every failure before the move to sending is
// provably not sent, and closes the delivery as such. After it, only the Agent's own refusal
// does: anything else leaves it sending for reconciliation.
func (r *QueueRunner) Send(ctx context.Context, d store.MemoDelivery) {
	notSent := func(why string) {
		log.Printf("memo queue: delivery %s not sent: %s", d.ID, why)
		r.closeNotSent(ctx, d, store.DeliveryClaimed)
	}
	plan, ok, err := r.plan(ctx, d)
	if err != nil {
		log.Printf("memo queue: delivery %s: %v", d.ID, err)
		return
	}
	if !ok {
		return // no longer claimed: another worker or reconciliation has it
	}
	if len(plan.messages) == 0 {
		notSent("no message is claimed by it")
		return
	}
	forge := slices.ContainsFunc(plan.messages, func(m store.Memo) bool { return memoref.IsForge(m.RefProvider) })
	if forge && len(plan.messages) != 1 {
		notSent("a GitLab or Gitea / Forgejo reference runs on its own")
		return
	}
	// The batch was formed under the settings of that moment: if the category's defaults changed
	// since, the messages may no longer share a recipe, and none is sent until they are grouped again.
	for _, m := range plan.messages[1:] {
		if memorecipe.Effective(plan.base, m) != memorecipe.Effective(plan.base, plan.messages[0]) {
			notSent("the batch no longer shares one recipe")
			return
		}
	}
	kind := agentkinds.InjectKind(plan.q.AgentKind)
	if err := agentkinds.CheckCreateKind(kind); err != nil {
		notSent("agent kind: " + err.Error())
		return
	}
	if aerr := r.cp.ProvidedRouteRefusal(ctx, d.MembershipID, plan.q.Route); aerr != nil {
		notSent("route: " + aerr.Message)
		return
	}
	identityID, ok, err := r.cp.Store().IdentityIDForMembership(ctx, d.MembershipID)
	if err != nil || !ok {
		notSent("the member is gone")
		return
	}
	res, aerr := r.cp.Resolve(ctx, identityID, d.MembershipID)
	if aerr != nil {
		notSent("resolve membership: " + aerr.Message)
		return
	}
	if on, err := r.cp.Store().GetTenantMemoQueues(ctx, res.MV.TenantID); err != nil || !on {
		notSent("memo queues are off for the tenant")
		return
	}
	if !r.wake(ctx, res, d) {
		return
	}
	if d.Auto && !r.autoAgentReports(ctx, res, d) {
		notSent("the Agent does not send the queue report, so nothing is fired into it by itself")
		return
	}
	if planHasReference(plan) {
		version := r.agentReferenceVersion(ctx, res, d)
		if version < agentsession.QueueRefsVersion {
			notSent("the Agent cannot show a reference, so a delivery that holds one is not sent to it")
			return
		}
		if forge && version < agentsession.QueueForgeRefsVersion {
			r.closeCreateRefusal(ctx, d, store.DeliveryClaimed, store.DeliveryRefusal{
				Status: http.StatusConflict, Code: "queue_forge_refs_unsupported",
				Message: "restart the workspace with an Agent that supports GitLab and Gitea / Forgejo references",
			})
			return
		}
	}
	if planHasCurator(plan) && !r.agentShowsTidy(ctx, res, d) {
		notSent("the Agent cannot take a derived message, so a delivery that holds one is not sent to it")
		return
	}
	if place, _ := memoQueuePlace(plan.c.Repo); place.space != "" && !r.agentRunsSpaces(ctx, res) {
		notSent("the Agent cannot start a run in a space, so a space's delivery is not sent to it")
		return
	}
	// The quota: the running sessions as the Agent counts them now, and, in the move to
	// sending below, every delivery whose session the count may not show yet.
	running, lim, countedAt := 0, 0, store.DeliveryTS(time.Now())
	if !r.cp.NativeRuntime() {
		lim = r.cp.SessionLimit(ctx, res)
	}
	if lim > 0 {
		n, err := r.cp.CountSessions(ctx, res.RT)
		if err != nil {
			notSent("count sessions: " + err.Error())
			return
		}
		running = n
	}
	if err := reserveDeliveryCreate(ctx, r.cp, res, d.ID); err != nil {
		notSent("reserve the key: " + err.Error())
		return
	}
	won, over, err := r.startSending(ctx, d, running, lim, countedAt)
	if err != nil || !won {
		// Lost to reconciliation (or another Control Plane's send): that writer owns it now.
		return
	}
	if over != "" {
		log.Printf("memo queue: delivery %s not sent: %s", d.ID, over)
		return
	}
	status, h, body, err := r.create(ctx, res, memoDeliveryCreateBody(d, plan))
	if err != nil {
		log.Printf("memo queue: delivery %s: create got no answer (%v); reconciliation settles it", d.ID, err)
		return
	}
	key := memoDeliveryKey(d.ID)
	outcome := ""
	if h.Get(agentsession.CreateKeyHeader) == key {
		outcome = h.Get(agentsession.CreateOutcomeHeader)
	}
	switch {
	case outcome == "created" && status >= 200 && status < 300 && sessionNameOf(body) != "":
		r.open(ctx, d, sessionNameOf(body))
	case outcome == "refused" && (status < 200 || status >= 300):
		log.Printf("memo queue: delivery %s: the Agent refused the create (%d %s)", d.ID, status, strings.TrimSpace(string(body)))
		if ref := queueCreateRefusal(status, body); ref != nil {
			ref.Recipe = memoRefusalRecipe(plan.q.AgentKind, plan.q.Model, plan.q.Effort, plan.q.Route)
			r.closeRefused(ctx, d, *ref)
			return
		}
		r.closeNotSent(ctx, d, store.DeliverySending)
	default:
		// An answer that does not carry the create's outcome: the Agent's own refusal of the
		// body before it took the key, or a proxy's error. Neither proves anything, but the
		// abandon answer does, now: not_created closes it as not sent, a create that began is
		// reported, and anything else is left to reconciliation.
		log.Printf("memo queue: delivery %s: create answered %d (outcome %q); asking the Agent", d.ID, status, outcome)
		cur := d
		cur.State = store.DeliverySending
		r.reconcileSending(ctx, &memoMemberView{res: res, liveOK: true}, cur)
	}
}

func planHasReference(p memoSendPlan) bool {
	for _, m := range p.messages {
		if m.RefKey != "" {
			return true
		}
	}
	return false
}

func planHasCurator(p memoSendPlan) bool {
	for _, m := range p.messages {
		if m.Provenance == store.MemoProvenanceCurator {
			return true
		}
	}
	return false
}

// agentShowsTidy checks the capability for a delivery that holds a derived message: the Agent
// must send the queueTidy marker. The answer is recorded on the queue (NoTidyAt), so that a fire
// leaves derived messages where they are while the Agent cannot take them.
func (r *QueueRunner) agentShowsTidy(ctx context.Context, res *Workspace, d store.MemoDelivery) bool {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	if err != nil {
		return false
	}
	at := ""
	if !env.ShowsTidy() {
		at = store.DeliveryTS(time.Now())
	}
	if err := r.cp.Store().SetMemoQueueNoTidy(ctx, d.QueueID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's tidy: %v", d.QueueID, err)
	}
	return env.ShowsTidy()
}

// agentReferenceVersion is the check of a delivery that holds a reference, made after the wake
// and before anything is reserved: the Agent must send the queueRefs marker. It records what it
// found on the queue, so that a fire leaves the references where they are while the Agent
// cannot show them. An Agent that does not answer is no evidence, and nothing is sent.
func (r *QueueRunner) agentReferenceVersion(ctx context.Context, res *Workspace, d store.MemoDelivery) int {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	if err != nil {
		return 0
	}
	at := ""
	if !env.ShowsReferences() {
		at = store.DeliveryTS(time.Now())
	}
	if err := r.cp.Store().SetMemoQueueNoRefs(ctx, d.QueueID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's references: %v", d.QueueID, err)
	}
	return env.QueueRefs
}

// agentRunsSpaces is the check of a space bucket's delivery, made after the wake and before
// anything is reserved: the Agent must send the queueSpace marker, or it would drop the space and
// start the run in home. An Agent that does not answer is no evidence, and nothing is sent.
func (r *QueueRunner) agentRunsSpaces(ctx context.Context, res *Workspace) bool {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	return err == nil && env.RunsSpaces()
}

// startSending moves a claimed delivery to sending, with the quota check in the same
// transaction: running sessions counted at countedAt, plus every other delivery of the member
// whose session that count may miss (sending, or sent or opened since). The membership lock
// orders two sends of one member, on any Control Plane, so the second sees the first. won is
// whether this send owns the delivery; over is set when the quota closed it as not sent.
func (r *QueueRunner) startSending(ctx context.Context, d store.MemoDelivery, running, lim int, countedAt string) (won bool, over string, err error) {
	wctx, cancel := memoWriteCtx(ctx)
	defer cancel()
	err = r.cp.Store().MemoTx(wctx, d.MembershipID, func(tx store.MemoTxOps) error {
		at := store.DeliveryTS(time.Now())
		to, outcome := store.DeliverySending, ""
		if lim > 0 {
			starting, err := tx.CountDeliveriesStartedSince(countedAt, d.ID)
			if err != nil {
				return err
			}
			if running+starting >= lim {
				to, outcome = store.DeliveryClosed, store.DeliveryNotSent
				over = fmt.Sprintf("concurrent session limit reached (%d running, %d starting, max %d)", running, starting, lim)
			}
		}
		ok, err := tx.MoveDelivery(d.ID, store.DeliveryClaimed, to, "", outcome, at)
		if err != nil || !ok {
			return err
		}
		won = true
		if to == store.DeliveryClosed {
			return tx.ReturnDeliveryMessages(d.ID)
		}
		return nil
	})
	return won && err == nil, over, err
}

// plan reads what a claimed delivery sends. ok is false when it is no longer claimed.
func (r *QueueRunner) plan(ctx context.Context, d store.MemoDelivery) (memoSendPlan, bool, error) {
	var p memoSendPlan
	claimed := false
	err := r.cp.Store().MemoTx(ctx, d.MembershipID, func(tx store.MemoTxOps) error {
		cur, ok, err := tx.GetDelivery(d.ID)
		if err != nil || !ok || cur.State != store.DeliveryClaimed {
			return err
		}
		claimed = true
		q, ok, err := tx.GetQueue(cur.QueueID)
		if err != nil || !ok {
			return err
		}
		c, ok, err := tx.GetCategory(cur.QueueID)
		if err != nil || !ok {
			return err
		}
		p.q, p.base, p.c = q, q, c
		rows, err := tx.ListMemosIn(c.Repo, c.Name)
		if err != nil {
			return err
		}
		byID := map[string]store.Memo{}
		for _, m := range rows {
			if m.DeliveryID == d.ID && m.State == store.MemoStateClaimed {
				byID[m.ID] = m
			}
		}
		for _, id := range cur.MessageIDs {
			if m, ok := byID[id]; ok {
				p.messages = append(p.messages, m)
			}
		}
		// The run uses the recipe its messages share (the claim batches only equal ones): the
		// category's settings with the first message's recipe over them.
		if len(p.messages) > 0 {
			p.q = memorecipe.WithRecipe(q, p.messages[0])
		}
		return nil
	})
	return p, claimed, err
}

// wake brings the workspace up and waits for the Agent, the schedule's path: the reaper
// keep-alive is taken before the wake, so a start that overruns cannot have its fresh
// container reclaimed under it. A failure here sent nothing, and closes the delivery as not
// sent. It reports whether the Agent is ready.
func (r *QueueRunner) wake(ctx context.Context, res *Workspace, d store.MemoDelivery) bool {
	if why := r.wakeAndWait(ctx, res); why != "" {
		log.Printf("memo queue: delivery %s not sent: %s", d.ID, why)
		r.closeNotSent(ctx, d, store.DeliveryClaimed)
		return false
	}
	return true
}

// wakeAndWait is the wake of a send and of a tidy run: the keep-alive first, then the start of a
// workspace that is not running, then the wait for the Agent. It answers why it failed, "" when
// the Agent is ready.
func (r *QueueRunner) wakeAndWait(ctx context.Context, res *Workspace) string {
	release, err := r.cp.TrackConnection(ctx, res.WS.ID)
	if err != nil {
		if errors.Is(err, agentsession.ErrWorkspaceStopping) {
			return "the workspace is stopping"
		}
		return "keep-alive: " + err.Error()
	}
	r.waker.ScheduleRelease(release)
	var wakeErr error
	if res.RT.State(ctx) != "running" {
		if aerr := r.waker.StartUnattended(ctx, res); aerr != nil {
			if aerr.Code == "quota_workspaces" {
				return "the tenant is at its running-workspace cap"
			}
			wakeErr = fmt.Errorf("wake: %s", aerr.Message)
		}
	}
	if err := r.waker.AwaitAgentReady(ctx, res.RT); err != nil {
		if wakeErr != nil {
			err = fmt.Errorf("%w (after %v)", err, wakeErr)
		}
		return "agent not ready: " + err.Error()
	}
	if wakeErr != nil {
		_ = r.cp.Store().SetWorkspaceState(ctx, res.WS.ID, "running")
		_ = r.cp.TouchWorkspace(ctx, res.WS.ID)
	}
	return ""
}

// reserveDeliveryCreate records the delivery's key on the Agent before its create is sent, so
// that abandon can later answer "not created" for it. Only an answer that names the key counts:
// an Agent without the route could never settle the key, and a create there could not be
// reconciled, so nothing is sent to it.
func reserveDeliveryCreate(ctx context.Context, cp CP, res *Workspace, deliveryID string) error {
	key := memoDeliveryKey(deliveryID)
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost,
		res.RT.Endpoint()+"/sessions-idempotency/"+url.PathEscape(key)+"/reserve", nil)
	if err != nil {
		return err
	}
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := cp.AgentRelayClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK || resp.Header.Get(agentsession.CreateKeyHeader) != key {
		return fmt.Errorf("the Agent answered %s without the key", resp.Status)
	}
	return nil
}

// create posts the session create. An error is no answer at all.
func (r *QueueRunner) create(ctx context.Context, res *Workspace, body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, res.RT.Endpoint()+"/sessions", bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := r.cp.AgentClient().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, resp.Header, b, nil
}

// memoDeliveryCreate is the Agent's POST /sessions body for a queue fire (the Agent slice's
// contract, issue #4162). The Agent composes the first prompt from QueueDelivery.
type memoDeliveryCreate struct {
	Dir      string             `json:"dir"`
	Worktree bool               `json:"worktree"`
	Kind     string             `json:"kind"`
	Driver   string             `json:"driver"`
	Model    string             `json:"model"`
	Effort   string             `json:"effort"`
	Route    *memoDeliveryRoute `json:"route,omitempty"`
	// Space names the space a space bucket's sessions start in; Dir is then "" and Worktree
	// false, because the Agent refuses a space combined with either.
	Space              *memoDeliverySpace   `json:"space,omitempty"`
	SpendCapUSD        float64              `json:"spend_cap_usd"`
	IdempotencyKey     string               `json:"idempotency_key"`
	IdempotencyDurable bool                 `json:"idempotency_durable"`
	Source             string               `json:"source"`
	QueueDelivery      memoDeliveryEnvelope `json:"queue_delivery"`
	// WorkItem is the session's work item, so its branch name and link follow the rules of a
	// session started from a work item. Set only when the items carry exactly one reference
	// between them.
	WorkItem *memoDeliveryWorkItem `json:"work_item,omitempty"`
}

// memoDeliveryWorkItem is the Agent's session_create work_item: the same object a launch from a
// work item in the Console sends, without the title, type and labels, which a reference does not
// keep (the item is never copied).
type memoDeliveryWorkItem struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	URL      string `json:"url,omitempty"`
}

// memoDeliverySpace is the Agent's session_create space target for an existing space.
type memoDeliverySpace struct {
	Folder string `json:"folder"`
}

type memoDeliveryRoute struct {
	Route string `json:"route"`
}

type memoDeliveryEnvelope struct {
	ID          string             `json:"id"`
	Queue       string             `json:"queue"`
	Label       string             `json:"label"`
	Instruction string             `json:"instruction"`
	Items       []memoDeliveryItem `json:"items"`
}

type memoDeliveryItem struct {
	// Reference is the work item the message points at, absent for none. Only an Agent that
	// sends the queueRefs marker is ever given one.
	Reference      *memoRefWire     `json:"reference,omitempty"`
	ID             string           `json:"id"`
	Kind           string           `json:"kind"`
	Body           string           `json:"body"`
	RefPath        string           `json:"refPath"`
	Attachments    []memoAttachment `json:"attachments"`
	Provenance     string           `json:"provenance"`
	Producer       string           `json:"producer"`
	ProducerOrigin string           `json:"producerOrigin"`
	// SourceProvenance and DerivedFrom are set on a curator item only: the provenance of the notes a
	// tidy run derived it from, and how many there were. Producer and ProducerOrigin are theirs.
	SourceProvenance string `json:"sourceProvenance,omitempty"`
	DerivedFrom      int    `json:"derivedFrom,omitempty"`
}

// memoDeliveryCreateBody builds the create. A queue with a repository gets a new worktree off
// it unless its settings say otherwise: two sessions in one working copy corrupt each other.
// A space has no repository to branch, so its sessions start in the space itself whatever the
// setting says. The common bucket has neither, so its sessions start where the Agent starts them.
func memoDeliveryCreateBody(d store.MemoDelivery, p memoSendPlan) []byte {
	place, _ := memoQueuePlace(p.c.Repo)
	kind := agentkinds.InjectKind(p.q.AgentKind)
	body := memoDeliveryCreate{
		Dir: place.dir, Worktree: p.q.Worktree && place.dir != "", Kind: kind, Driver: agentkinds.InjectDriver(kind),
		Model: p.q.Model, Effort: p.q.Effort, SpendCapUSD: p.q.SpendCapUSD,
		IdempotencyKey: memoDeliveryKey(d.ID), IdempotencyDurable: true, Source: "queue",
		QueueDelivery: memoDeliveryEnvelope{ID: d.ID, Queue: p.c.ID, Label: p.c.Repo + "/" + p.c.Name,
			Instruction: p.q.Instruction, Items: make([]memoDeliveryItem, 0, len(p.messages))},
	}
	if place.space != "" {
		body.Space = &memoDeliverySpace{Folder: place.space}
	}
	if p.q.Route != "" {
		body.Route = &memoDeliveryRoute{Route: p.q.Route}
	}
	refs := 0
	var item *memoDeliveryWorkItem
	for _, m := range p.messages {
		atts := parseMemoAttachments(m.Attachments)
		if atts == nil {
			atts = []memoAttachment{}
		}
		it := memoDeliveryItem{ID: m.ID, Kind: m.Kind, Body: m.Body,
			RefPath: m.RefPath, Attachments: atts, Provenance: memoEffectiveProvenance(m), Producer: m.Producer,
			ProducerOrigin: m.ProducerOrigin, Reference: memoRefToWire(m)}
		if m.Provenance == store.MemoProvenanceCurator {
			it.SourceProvenance, it.DerivedFrom = m.SourceProvenance, len(decodeIDs(m.DerivedFrom))
		}
		body.QueueDelivery.Items = append(body.QueueDelivery.Items, it)
		if m.RefKey != "" {
			refs++
			item = &memoDeliveryWorkItem{Provider: m.RefProvider, Key: m.RefKey}
			if memoref.IsForge(m.RefProvider) {
				item.URL = m.RefURL
			}
		}
	}
	if refs == 1 {
		body.WorkItem = item
	}
	b, _ := json.Marshal(body)
	return b
}
