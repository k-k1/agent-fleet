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
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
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
