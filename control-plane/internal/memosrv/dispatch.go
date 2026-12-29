package memosrv

// Message queues, step 3 (ADR 0137 sections 6 and 7, issue #4204): the dispatcher, the fires a
// queue makes by itself. It runs in the scheduler's tick after the settle pass.
//
// Everything it decides is a level read from stored state: whether a queue is open, draining,
// paused, over its count of the day, held by a usage limit or by an Agent that sends no report.
// No counter lives in memory, so a restart or a second Control Plane loses nothing. A fire goes
// through the same reserve-and-claim as "fire now" (memoReserveAndClaim, under the membership
// row's lock), so two Control Planes never start more sessions than there are free slots, and a
// slot is free only when the delivery that held it is closed (delivery.go, the occupancy rule).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/cronspec"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoafter"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoref"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// memoQueueBlockedKind is the notification of a message blocked by its prerequisites for longer
// than its queue's max_task_hours, counted from when it became pending.
const memoQueueBlockedKind = "memo-queue-blocked"

const (
	// memoDispatchBudget bounds one tick's dispatch pass, as memoSettleBudget bounds the settle pass.
	memoDispatchBudget = 45 * time.Second
	// memoThresholdQuiet is how long nothing may have been added to a threshold queue before it
	// opens, so that ten messages added in one go start together.
	memoThresholdQuiet = time.Minute
	// memoBreakerRun is how many deliveries in a row must end badly to pause a queue, memoBreakerLook
	// how many of the newest are looked at for them (undecided ones may lie in front), and
	// memoQuickTurn what counts as "within a minute".
	memoBreakerRun  = 2
	memoBreakerLook = 20
	memoQuickTurn   = store.MemoQuickTurnMs * time.Millisecond
	// memoSettleWakeEvery is the least time between two wakes of one queue made only to settle:
	// the workspace needs its time to start, and every wake counts against the day.
	memoSettleWakeEvery = 10 * time.Minute
	memoFiresWindow     = 24 * time.Hour
	// memoWakesPerTick bounds the wakes made only to settle that one tick starts: the tick waits
	// for every one of them, and a cold start takes minutes.
	memoWakesPerTick = 2
	// memoClosedTurnWindow is how long after its close a delivery is still read for the first turn
	// of its session, and memoClosedTurnsPerTick how many are read in a tick.
	memoClosedTurnWindow   = memoafter.ClosedTurnWindow
	memoClosedTurnsPerTick = 50
)

// Notification kinds of the dispatcher. Their wording is the Console slice's (#4217).
const (
	memoPausedKind      = "memo-queue-paused"
	memoWaitingKind     = "memo-queue-waiting"
	memoUnconfirmedKind = "memo-delivery-unconfirmed"
)

// memoQueueWork is one enabled queue with what it has waiting.
type memoQueueWork struct {
	q       store.MemoQueue
	pending store.QueuePending
}

// memoMemberWork is one member's enabled queues.
type memoMemberWork struct {
	membershipID string
	queues       []*memoQueueWork
	// oldest is the creation time of the oldest pending message of any of its queues, "" when
	// none waits: members are served oldest first.
	oldest string
}

// Dispatch fires queues that are open by themselves, at most room deliveries, oldest waiting
// message first across a member's queues and across members, one member at a time in turn so
// that a member with many queues does not starve the others. It answers the claimed deliveries,
// and the wakes the tick runs in its fire slots.
func (r *QueueRunner) Dispatch(ctx context.Context, now time.Time, room int) ([]store.MemoDelivery, []func(context.Context)) {
	r.wakeJobs, r.tidyJobs = nil, nil
	ctx, cancel := context.WithTimeout(ctx, memoDispatchBudget)
	defer cancel()
	queues, err := r.cp.Store().ListEnabledMemoQueues(ctx)
	if err != nil {
		log.Printf("memo queue: list enabled queues: %v", err)
		return nil, nil
	}
	if len(queues) == 0 {
		return nil, nil
	}
	stats, err := r.cp.Store().ListQueuePendingStats(ctx)
	if err != nil {
		log.Printf("memo queue: pending stats: %v", err)
		return nil, nil
	}
	live, err := r.cp.Store().ListLiveMemoDeliveries(ctx)
	if err != nil {
		log.Printf("memo queue: list deliveries: %v", err)
		return nil, nil
	}
	views := r.tickViews
	if views == nil {
		views = map[string]*memoMemberView{}
	}
	members := groupMemoMembers(queues, stats)
	tenantOn := map[string]bool{}
	ready := make([]*memoMemberWork, 0, len(members))
	liveBy := map[string][]store.MemoDelivery{}
	for _, d := range live {
		liveBy[d.MembershipID] = append(liveBy[d.MembershipID], d)
	}
	for _, m := range members {
		if ctx.Err() != nil {
			break
		}
		res := r.resolveMember(ctx, m.membershipID)
		if res == nil {
			continue
		}
		on, known := tenantOn[res.MV.TenantID]
		if !known {
			on, err = r.cp.Store().GetTenantMemoQueues(ctx, res.MV.TenantID)
			if err != nil {
				continue
			}
			tenantOn[res.MV.TenantID] = on
		}
		if !on {
			continue
		}
		for _, w := range m.queues {
			r.houseKeep(ctx, w, liveBy[m.membershipID], now)
		}
		for _, w := range m.queues {
			if w.q.Tidy {
				r.takeOverTidy(ctx, m.membershipID, now)
				break
			}
		}
		ready = append(ready, m)
	}
	var out []store.MemoDelivery
	// Round after round, one fire per member: the member whose oldest message waited longest first.
	for room > 0 && ctx.Err() == nil {
		sort.SliceStable(ready, func(i, j int) bool { return olderPending(ready[i].oldest, ready[j].oldest) })
		fired := false
		for _, m := range ready {
			if room <= 0 || ctx.Err() != nil {
				break
			}
			if d, ok := r.fireOneOf(ctx, views, m, liveBy[m.membershipID], now); ok {
				out = append(out, d)
				room--
				fired = true
			}
		}
		if !fired {
			break
		}
		// What is pending has changed: read it again, and the member's deliveries with it.
		if stats, err = r.cp.Store().ListQueuePendingStats(ctx); err != nil {
			break
		}
		if live, err = r.cp.Store().ListLiveMemoDeliveries(ctx); err != nil {
			break
		}
		liveBy = map[string][]store.MemoDelivery{}
		for _, d := range live {
			liveBy[d.MembershipID] = append(liveBy[d.MembershipID], d)
		}
		for _, m := range ready {
			m.oldest = ""
			for _, w := range m.queues {
				w.pending = stats[w.q.CategoryID]
				if w.pending.Count > 0 && olderPending(w.pending.Oldest, m.oldest) {
					m.oldest = w.pending.Oldest
				}
			}
		}
	}
	// Wakes made only to settle do not need a free room: a tick whose sends filled it still wakes.
	woke := map[string]bool{}
	for _, m := range ready {
		for _, w := range m.queues {
			if woke[m.membershipID] || ctx.Err() != nil || len(r.wakeJobs) >= memoWakesPerTick {
				break
			}
			if w.pending.Count == 0 {
				continue
			}
			before := len(r.wakeJobs)
			r.wakeQueue(ctx, views, w, liveBy[m.membershipID], now)
			if len(r.wakeJobs) == before {
				// Not held by deliveries to settle: perhaps by PR snapshots only a running Agent reads.
				r.prWake(ctx, views, w, now)
			}
			woke[m.membershipID] = len(r.wakeJobs) > before // one wake of a workspace per tick
		}
	}
	return out, append(r.wakeJobs, r.tidyJobs...)
}

// wakeQueue wakes the stopped workspace of a queue that would fire but for deliveries only a
// running Agent can settle (settleWake).
func (r *QueueRunner) wakeQueue(ctx context.Context, views map[string]*memoMemberView, w *memoQueueWork,
	live []store.MemoDelivery, now time.Time) {
	q := w.q
	if q.Paused || !q.Enabled || q.NoReportAt != "" {
		return
	}
	if open, _ := openState(q, w.pending, now); !open {
		return
	}
	v := r.viewOf(ctx, views, q.MembershipID)
	if v == nil || v.res.RT.State(ctx) != "stopped" {
		return
	}
	r.settleWake(ctx, w, live, now)
}

// notSentBackoff is how long a queue waits after deliveries that closed as not sent: the Agent
// refused, the wake failed or a quota held. It doubles with each one in a row, from five
// minutes to four hours, so a refusing Agent does not use up the day's fires a minute at a time
// (ADR 0137 section 6: the queue backs off, it is not a failure). A held refusal (closeRefused)
// neither counts nor ends the run: its messages went to held, and the next ones may well be sent,
// but a not-sent close beside it still waits. RecentQueueDeliveries leaves held refusals out
// already; the skip here keeps the rule for any list. The wait runs from the latest close of the
// run, not the newest delivery's: deliveries sent side by side close in any order.
func notSentBackoff(ds []store.MemoDelivery) (time.Time, bool) {
	n, last := 0, ""
	for _, d := range ds {
		if d.State != store.DeliveryClosed || d.Outcome != store.DeliveryNotSent {
			break
		}
		if d.RefusalHeld {
			continue
		}
		n++
		last = max(last, d.ClosedAt)
	}
	if n == 0 {
		return time.Time{}, false
	}
	wait := 5 * time.Minute << min(n-1, 6)
	if wait > 4*time.Hour {
		wait = 4 * time.Hour
	}
	closed, err := time.Parse("2006-01-02T15:04:05.000000Z", last)
	if err != nil {
		return time.Time{}, false
	}
	return closed.Add(wait), true
}

// olderPending orders by oldest waiting message, a member with none last.
func olderPending(a, b string) bool {
	if a == "" {
		return false
	}
	return b == "" || a < b
}

func groupMemoMembers(queues []store.MemoQueue, stats map[string]store.QueuePending) []*memoMemberWork {
	byID := map[string]*memoMemberWork{}
	var out []*memoMemberWork
	for _, q := range queues {
		m := byID[q.MembershipID]
		if m == nil {
			m = &memoMemberWork{membershipID: q.MembershipID}
			byID[q.MembershipID] = m
			out = append(out, m)
		}
		w := &memoQueueWork{q: q, pending: stats[q.CategoryID]}
		m.queues = append(m.queues, w)
		if w.pending.Count > 0 && olderPending(w.pending.Oldest, m.oldest) {
			m.oldest = w.pending.Oldest
		}
	}
	return out
}

// resolveMember resolves a member's workspace without waking it or asking its Agent.
func (r *QueueRunner) resolveMember(ctx context.Context, membershipID string) *Workspace {
	identityID, ok, err := r.cp.Store().IdentityIDForMembership(ctx, membershipID)
	if err != nil || !ok {
		return nil
	}
	res, aerr := r.cp.Resolve(ctx, identityID, membershipID)
	if aerr != nil {
		return nil
	}
	return res
}

// --- Housekeeping: the breaker, draining, and the member's waiting notice ---------------------

// houseKeep keeps the stored state of one queue in step with what the deliveries say, whether or
// not anything waits to be fired.
func (r *QueueRunner) houseKeep(ctx context.Context, w *memoQueueWork, live []store.MemoDelivery, now time.Time) {
	q := w.q
	if !q.Enabled {
		// A disabled queue is not draining: turning it on again starts its threshold anew.
		if q.Draining {
			if err := r.cp.Store().SetMemoQueueDraining(ctx, q.CategoryID, false); err != nil {
				log.Printf("memo queue: queue %s: end draining: %v", q.CategoryID, err)
			}
		}
		return
	}
	if q.Draining && w.pending.Held == 0 {
		if err := r.cp.Store().SetMemoQueueDraining(ctx, q.CategoryID, false); err != nil {
			log.Printf("memo queue: queue %s: end draining: %v", q.CategoryID, err)
		}
	}
	if !q.Paused {
		r.checkBreaker(ctx, q, now)
	}
	r.checkWaiting(ctx, q, live)
	if w.pending.Count > w.pending.Eligible {
		r.checkAfter(ctx, q, now)
	}
}

// checkAfter puts to held every pending message of a queue that waits for a prerequisite that can
// no longer be satisfied, with the reason, and tells the member once about each message that has
// waited for its prerequisites longer than the queue's max_task_hours since it became pending
// (ADR 0137, addendum 2026-11-19). It runs behind the membership lock, from the rows as they are.
func (r *QueueRunner) checkAfter(ctx context.Context, q store.MemoQueue, now time.Time) {
	var late, blocked []memoafter.Blocked
	hours := memoQueueTaskHours(q)
	err := r.cp.Store().MemoTx(ctx, q.MembershipID, func(tx store.MemoTxOps) error {
		late, blocked = nil, nil
		c, ok, err := tx.GetCategory(q.CategoryID)
		if err != nil || !ok {
			return err
		}
		cur, ok, err := tx.GetQueue(q.CategoryID)
		if err != nil || !ok {
			return err
		}
		rows, err := tx.ListMemosIn(c.Repo, c.Name)
		if err != nil {
			return err
		}
		hours = memoQueueTaskHours(cur)
		late, blocked, err = memoafter.HoldUnsatisfiable(tx, rows, now, now.Add(-time.Duration(hours)*time.Hour))
		return err
	})
	if err != nil {
		log.Printf("memo queue: queue %s: prerequisites: %v", q.CategoryID, err)
		return
	}
	r.notifyPRStale(ctx, q, blocked, now)
	for _, b := range late {
		// Told once per occurrence: the message and the release it waits under.
		r.notifyQueueRow(ctx, q, memoQueueBlockedKind, "memo-blocked-"+b.Memo.ID+"-"+b.Memo.ReleasedAt,
			map[string]any{"memo_id": b.Memo.ID, "memo_label": memoafter.Label(b.Memo), "after": b.Items,
				"max_task_hours": hours})
	}
}

// turnBad reports whether a delivery's first turn counts against the queue (store.TurnBad).
func turnBad(d store.MemoDelivery) bool { return store.TurnBad(d) }

// turnUndecided reports whether the breaker cannot judge a first turn yet: it is bad only for want
// of the run's last answer, which is read once the delivery closed. Only the first try of that read
// is waited for: a run that failed at its start may leave a transcript that never decides, and
// waiting out the window for it would let such runs go on starting. The settle pass tries the read
// in the tick of the close, before the breaker looks, so a closed run frees no slot undecided
// unless that pass ran out of budget. A Done: read later still clears the turn.
func turnUndecided(d store.MemoDelivery, now time.Time) bool {
	if !store.TurnAwaitsAnswer(d) {
		return false
	}
	return d.State != store.DeliveryClosed ||
		(d.AnswerTriedAt == "" && d.ClosedAt >= store.DeliveryTS(now.Add(-memoAnswerWindow)))
}

// breakerRun finds the newest memoBreakerRun deliveries in a row that ended badly, in ds (newest
// first), with no good one after them. An undecided delivery is passed over but joins nothing: the
// bad ones on its two sides are not in a row while it may still turn out good, and a queue that
// always has one in front must not hide the bad ones behind it.
func breakerRun(ds []store.MemoDelivery, now time.Time) []store.MemoDelivery {
	var run []store.MemoDelivery
	for _, d := range ds {
		switch {
		case turnUndecided(d, now):
			run = nil
		case !turnBad(d):
			return nil
		default:
			if run = append(run, d); len(run) == memoBreakerRun {
				return run
			}
		}
	}
	return nil
}

// checkBreaker pauses a queue whose last two deliveries with a recorded first turn, created
// since it was last resumed, both ended badly (breakerRun), and tells the member once. The decision is made
// again behind the membership lock, from the stored queue and deliveries, where a resume made
// since this tick began has already moved breaker_after: failures from before it are not
// counted again.
func (r *QueueRunner) checkBreaker(ctx context.Context, q store.MemoQueue, now time.Time) {
	var reason, eventID string
	err := r.cp.Store().MemoTx(ctx, q.MembershipID, func(tx store.MemoTxOps) error {
		cur, ok, err := tx.GetQueue(q.CategoryID)
		if err != nil || !ok || cur.Paused {
			return err
		}
		ds, err := tx.RecentTurnDeliveries(q.CategoryID, cur.BreakerAfter, memoBreakerLook)
		if err != nil {
			return err
		}
		run := breakerRun(ds, now)
		if run == nil {
			return nil
		}
		var outcomes []string
		for _, d := range run {
			o := d.TurnOutcome
			if o == "" {
				o = "ended within a minute"
			}
			outcomes = append(outcomes, o)
		}
		why := "the first turns of the last two runs ended badly: " + strings.Join(outcomes, ", ")
		won, err := tx.PauseQueue(q.CategoryID, store.DeliveryTS(now), why)
		if err != nil || !won {
			return err
		}
		reason, eventID = why, "memo-paused-"+q.CategoryID+"-"+run[0].ID
		return nil
	})
	if err != nil {
		log.Printf("memo queue: queue %s: breaker: %v", q.CategoryID, err)
		return
	}
	if eventID != "" {
		// Told once per occurrence: the EventID is the newest of the two deliveries.
		r.notifyQueueRow(ctx, q, memoPausedKind, eventID, map[string]any{"reason": reason})
	}
}

// checkWaiting tells the member once when every slot of a queue is held by a session that waits
// for a person. The occurrence is the set of deliveries, so the same ones are told only once.
func (r *QueueRunner) checkWaiting(ctx context.Context, q store.MemoQueue, live []store.MemoDelivery) {
	var ids []string
	all := 0
	for _, d := range live {
		if d.QueueID != q.CategoryID {
			continue
		}
		all++
		if d.State == store.DeliveryOpen && d.Reported && d.HeldBy == store.HeldPerson {
			ids = append(ids, d.ID)
		}
	}
	if len(ids) == 0 || len(ids) != all || all < q.MaxActive {
		return
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	r.notifyQueueRow(ctx, q, memoWaitingKind, "memo-waiting-"+q.CategoryID+"-"+hex.EncodeToString(sum[:6]),
		map[string]any{"deliveries": ids})
}

func (r *QueueRunner) notifyQueue(ctx context.Context, d store.MemoDelivery, kind, eventID string, payload map[string]any) {
	r.notifyQueueRow(ctx, store.MemoQueue{CategoryID: d.QueueID, MembershipID: d.MembershipID}, kind, eventID, payload)
}

// notifyQueueRow inserts a notification of a queue. The EventID makes it told once: a second
// insert, by another Control Plane or a later tick, does nothing.
func (r *QueueRunner) notifyQueueRow(ctx context.Context, q store.MemoQueue, kind, eventID string, payload map[string]any) {
	label := q.CategoryID
	if cats, err := r.cp.Store().ListCategories(ctx, q.MembershipID); err == nil {
		for _, c := range cats {
			if c.ID == q.CategoryID {
				label = c.Repo + "/" + c.Name
			}
		}
	}
	payload["queue_id"], payload["label"] = q.CategoryID, label
	b, _ := json.Marshal(payload)
	if err := r.cp.Store().InsertNotification(ctx, store.Notification{
		EventID: eventID, MembershipID: q.MembershipID, Kind: kind, TargetType: "memo-queue", TargetID: q.CategoryID,
		DisplayName: label, Payload: string(b), CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		log.Printf("memo queue: queue %s: notify %s: %v", q.CategoryID, kind, err)
	}
}

// --- Open conditions ---------------------------------------------------------------------------

// windowOpen reports whether now lies within openMinutes after a time the cron matches, in the
// queue's zone (UTC when it names none).
func windowOpen(q store.MemoQueue, now time.Time) bool {
	f, err := cronspec.Parse(q.OpenCron)
	if err != nil || q.OpenMinutes < 1 {
		return false
	}
	t := now.In(cronspec.Location(q.TZ)).Truncate(time.Minute)
	for i := 0; i < q.OpenMinutes; i++ {
		if cronspec.Match(f, t.Add(-time.Duration(i)*time.Minute)) {
			return true
		}
	}
	return false
}

// quietSince reports whether nothing was added or released at or after latest within the last
// memoThresholdQuiet. A stamp that cannot be read does not hold a queue back.
func quietSince(latest string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, latest)
	if err != nil {
		return true
	}
	return !t.After(now.Add(-memoThresholdQuiet))
}

// openCheck says whether the queue is open now and, when it is not, why and until when. For a
// threshold queue startDrain says it has just begun to drain (to be written with the claim).
func openCheck(q store.MemoQueue, pending store.QueuePending, now time.Time) (open, startDrain bool, why *Waiting) {
	switch {
	case q.OpenCron != "":
		if windowOpen(q, now) {
			return true, false, nil
		}
		w := &Waiting{Reason: waitWindowClosed}
		if next, err := cronspec.Next(q.OpenCron, now, cronspec.Location(q.TZ)); err == nil {
			w.Until = untilOf(next)
		}
		return false, false, w
	case q.OpenAfter > 0:
		if q.Draining {
			return true, false, nil
		}
		// Only the messages a claim may take count towards the threshold: one blocked by its
		// prerequisites holds no place in it (ADR 0137, addendum 2026-11-19).
		if pending.Eligible < q.OpenAfter {
			return false, false, &Waiting{Reason: waitBelowThreshold,
				Detail: &WaitingDetail{Needed: q.OpenAfter, Waiting: pending.Eligible, Blocked: pending.Count - pending.Eligible - pending.Deferred - pending.Scheduled, Deferred: pending.Deferred, Scheduled: pending.Scheduled}}
		}
		if !quietSince(pending.Latest, now) {
			w := &Waiting{Reason: waitQuietMinute}
			if t, err := time.Parse(time.RFC3339, pending.Latest); err == nil {
				w.Until = untilOf(t.Add(memoThresholdQuiet))
			}
			return false, false, w
		}
		return true, true, nil
	}
	return true, false, nil
}

// openState is openCheck without the reason.
func openState(q store.MemoQueue, pending store.QueuePending, now time.Time) (open, startDrain bool) {
	open, startDrain, _ = openCheck(q, pending, now)
	return open, startDrain
}

// --- One fire ------------------------------------------------------------------------------------

// fireOneOf fires at most one delivery for a member: the queue whose oldest pending message has
// waited longest among those that may fire now.
func (r *QueueRunner) fireOneOf(ctx context.Context, views map[string]*memoMemberView, m *memoMemberWork,
	live []store.MemoDelivery, now time.Time) (store.MemoDelivery, bool) {
	cands := make([]*memoQueueWork, 0, len(m.queues))
	for _, w := range m.queues {
		if w.pending.Eligible > 0 {
			cands = append(cands, w)
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].pending.Oldest < cands[j].pending.Oldest })
	for _, w := range cands {
		if ctx.Err() != nil {
			break
		}
		if d, ok := r.fireQueue(ctx, views, w, live, now); ok {
			return d, true
		}
	}
	return store.MemoDelivery{}, false
}

// fireQueue tries one automatic fire of a queue. It reports whether a delivery was claimed.
func (r *QueueRunner) fireQueue(ctx context.Context, views map[string]*memoMemberView, w *memoQueueWork,
	live []store.MemoDelivery, now time.Time) (store.MemoDelivery, bool) {
	q := w.q
	if q.Paused || !q.Enabled {
		return store.MemoDelivery{}, false
	}
	if open, _ := openState(q, w.pending, now); !open {
		return store.MemoDelivery{}, false
	}
	v := r.viewOf(ctx, views, q.MembershipID)
	if v == nil {
		return store.MemoDelivery{}, false
	}
	res := v.res
	// tidyKnown is whether this tick has seen the Agent's tidy marker: a running workspace is asked
	// now, a stopped one is not, and its queue's last finding stands until a running one shows it.
	tidyKnown, tidyOK := false, false
	switch res.RT.State(ctx) {
	case "running":
		// A running workspace is asked now: only an Agent that sends the report is fired into by itself.
		if !v.liveOK {
			return store.MemoDelivery{}, false
		}
		if !v.report {
			r.setNoReport(ctx, q, store.DeliveryTS(now))
			return store.MemoDelivery{}, false
		}
		r.setNoReport(ctx, q, "")
		r.setNoRefs(ctx, q, !v.refs)
		r.setNoTidy(ctx, q, !v.tidy)
		tidyKnown, tidyOK = true, v.tidy
	case "stopped":
		// A stopped workspace is not asked. One found without the report stays skipped until a
		// running workspace shows it (the send checks again after its wake).
		if q.NoReportAt != "" {
			return store.MemoDelivery{}, false
		}
	default:
		return store.MemoDelivery{}, false
	}
	running, limit := -1, 0
	if !r.cp.NativeRuntime() {
		limit = r.cp.SessionLimit(ctx, res)
		if limit > 0 && res.RT.State(ctx) == "running" {
			if n, err := r.cp.CountSessions(ctx, res.RT); err == nil {
				running = n
			}
		}
	}
	var out store.MemoDelivery
	var job *memoTidyJob
	claimed := false
	err := r.cp.Store().MemoTxSwitch(ctx, q.MembershipID, func(tx store.MemoTxOps) error {
		// Everything below is read again behind the membership lock: what the tick read before
		// the lock (the queue, the tenant switch, a usage limit, the deliveries) may be old.
		on, err := tx.LockTenantSwitch()
		if err != nil {
			return err
		}
		cur, ok, err := tx.GetQueue(q.CategoryID)
		if err != nil || !ok {
			return err
		}
		// A run that has been running too long is ended first: it would hold this queue back.
		if _, err := memoTidyTakeOver(tx, now); err != nil {
			return err
		}
		// The rules of "may this queue fire now" are memoWaitingFor's, which the member's list reads
		// too; the Agent's report was decided above, against the running workspace.
		why, start, err := memoWaitingFor(tx, memoWaitInput{q: cur, tenantOn: on, now: now, skipNoReport: true,
			pending: func() (store.QueuePending, error) {
				c, ok, err := tx.GetCategory(q.CategoryID)
				if err != nil || !ok {
					return store.QueuePending{}, err
				}
				rows, err := tx.ListMemosIn(c.Repo, c.Name)
				if err != nil {
					return store.QueuePending{}, err
				}
				if rows, err = memoHoldInvalidRecipes(tx, cur, rows); err != nil {
					return store.QueuePending{}, err
				}
				return pendingOf(rows, memoRecipeEligible(cur, memoafter.EligibleIn(memoafter.TxLookup(tx, rows, now))), now), nil
			}})
		if err != nil || why != nil {
			return err
		}
		// Tidying comes after "may fire" and before the claim. "Fire now" never gets here: the press
		// claims what the person sees.
		if cur.Tidy && (tidyOK || (!tidyKnown && cur.NoTidyAt == "")) {
			c, ok, err := tx.GetCategory(q.CategoryID)
			if err != nil || !ok {
				return err
			}
			j, hold, err := r.reserveTidy(tx, cur, c, start, now)
			if err != nil || hold {
				return err
			}
			if j != nil {
				job = j
				return nil
			}
		}
		capacity, err := tx.MemoRunCapacity(q.CategoryID)
		if err != nil {
			return err
		}
		d, aerr, err := memoReserveAndClaim(tx, q.CategoryID, "", capacity, running, limit, true)
		if err != nil {
			return err
		}
		if aerr != nil {
			return nil // no slot, nothing pending, a quota: not now, and nothing is marked
		}
		if start {
			if err := tx.SetQueueDraining(q.CategoryID, true); err != nil {
				return err
			}
		}
		if start || cur.Draining {
			// If this batch returns as not sent, the drain it belonged to goes on.
			if err := tx.MarkDeliveryDrain(d.ID); err != nil {
				return err
			}
		}
		d.MembershipID = q.MembershipID // the claim does not carry it, and the send looks the delivery up by it
		out, claimed = d, true
		return nil
	})
	if err != nil {
		log.Printf("memo queue: queue %s: fire by itself: %v", q.CategoryID, err)
		return store.MemoDelivery{}, false
	}
	if job != nil {
		r.tidyJobs = append(r.tidyJobs, func(ctx context.Context) { r.runTidy(ctx, job) })
	}
	return out, claimed
}

// pendingOf summarizes the pending messages of a bucket the way ListQueuePendingStats does.
// eligible says whether a message's prerequisites are satisfied (memoafter.EligibleIn), the Go side of
// the statistics' SQL.
func pendingOf(rows []store.Memo, eligible func(store.Memo) bool, now time.Time) store.QueuePending {
	var p store.QueuePending
	for _, m := range rows {
		if m.State == store.MemoStatePending {
			p.Held++
		}
		if m.State != store.MemoStatePending || m.SentAt != "" || m.SendToken != "" || m.DeliveryID != "" {
			continue
		}
		p.Count++
		if memoafter.Waits(m, now) {
			if memoafter.Deferred(m, now) {
				p.Deferred++
			} else {
				p.Scheduled++
			}
			if at := memoafter.WaitUntil(m); p.NextAt == "" || at < p.NextAt {
				p.NextAt = at
			}
		}
		// Refs and Curators count only what a claim could take, as the statistics' SQL does.
		if eligible(m) {
			p.Eligible++
			if m.RefKey != "" {
				p.Refs++
			}
			if m.Provenance == store.MemoProvenanceCurator {
				p.Curators++
			}
		}
		if p.Oldest == "" || m.CreatedAt < p.Oldest {
			p.Oldest = m.CreatedAt
		}
		for _, t := range []string{m.CreatedAt, m.ReleasedAt} {
			if t > p.Latest {
				p.Latest = t
			}
		}
	}
	return p
}

func (r *QueueRunner) setNoReport(ctx context.Context, q store.MemoQueue, at string) {
	if q.NoReportAt == at || (at != "" && q.NoReportAt != "") {
		return
	}
	if err := r.cp.Store().SetMemoQueueNoReport(ctx, q.CategoryID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's report: %v", q.CategoryID, err)
	}
}

// setNoRefs keeps the queue's mark of an Agent that cannot show a reference in line with the
// Agent a running workspace answered with.
func (r *QueueRunner) setNoRefs(ctx context.Context, q store.MemoQueue, none bool) {
	at := ""
	if none {
		if q.NoRefsAt != "" {
			return
		}
		at = store.DeliveryTS(time.Now())
	}
	// A clear is written whatever q says: q may be older than the row, and the write changes
	// nothing when the mark is already empty.
	if err := r.cp.Store().SetMemoQueueNoRefs(ctx, q.CategoryID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's references: %v", q.CategoryID, err)
	}
}

// setNoTidy keeps the queue's mark of an Agent that cannot tidy in line with the Agent a running
// workspace answered with, as setNoRefs does for references. A later finding of a running
// workspace clears it; so does a send that finds the marker. The queue's settings do not.
func (r *QueueRunner) setNoTidy(ctx context.Context, q store.MemoQueue, none bool) {
	at := ""
	if none {
		if q.NoTidyAt != "" {
			return
		}
		at = store.DeliveryTS(time.Now())
	}
	if err := r.cp.Store().SetMemoQueueNoTidy(ctx, q.CategoryID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's tidy: %v", q.CategoryID, err)
	}
}

// viewOf is view, which reads the workspace once per tick and member.
func (r *QueueRunner) viewOf(ctx context.Context, views map[string]*memoMemberView, membershipID string) *memoMemberView {
	return r.view(ctx, views, membershipID)
}

// autoAgentReports is the check of a delivery fired by itself, after its wake: the Agent must
// send the queue report. It records what it found on the queue, so that a workspace without the
// report is not woken again for it.
func (r *QueueRunner) autoAgentReports(ctx context.Context, res *Workspace, d store.MemoDelivery) bool {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	if err != nil {
		return false // nothing is known of the Agent, and nothing has been sent
	}
	at := ""
	if !env.ReportsQueue() {
		at = store.DeliveryTS(time.Now())
	}
	if err := r.cp.Store().SetMemoQueueNoReport(ctx, d.QueueID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's report: %v", d.QueueID, err)
	}
	return env.ReportsQueue()
}

// --- Wakes made only to settle ---------------------------------------------------------------------

// settleWake wakes a stopped workspace when the deliveries that hold every slot of an open queue
// with pending messages are ones only a running Agent can settle (settleNeedsAgent). It reports whether the queue is held by them (so no fire is
// tried this tick), and counts the wake as a fire of the day by a closed row with outcome wake.
func (r *QueueRunner) settleWake(ctx context.Context, w *memoQueueWork, live []store.MemoDelivery, now time.Time) bool {
	q := w.q
	var mine []store.MemoDelivery
	for _, d := range live {
		if d.QueueID == q.CategoryID {
			mine = append(mine, d)
		}
	}
	if len(mine) < q.MaxActive || len(mine) == 0 {
		return false
	}
	for _, d := range mine {
		if !settleNeedsAgent(d) {
			return false
		}
	}
	res := r.resolveMember(ctx, q.MembershipID)
	if res == nil {
		return true
	}
	wakeRow := store.MemoDelivery{ID: store.NewID(), QueueID: q.CategoryID, State: store.DeliveryClosed, Outcome: store.DeliveryWake,
		MessageIDs: []string{}, CreatedAt: store.DeliveryTS(now), UpdatedAt: store.DeliveryTS(now), ClosedAt: store.DeliveryTS(now), Auto: true}
	record := false
	var held []store.MemoDelivery // the deliveries behind the wake, as read under the lock
	err := r.cp.Store().MemoTxSwitch(ctx, q.MembershipID, func(tx store.MemoTxOps) error {
		// The same conditions as the snapshot above, read again behind the lock: a switch turned
		// off, a queue disabled or paused, a cap lowered, or a slot freed since this tick read
		// them makes a wake that nothing needs.
		if on, err := tx.LockTenantSwitch(); err != nil || !on {
			return err
		}
		cur, ok, err := tx.GetQueue(q.CategoryID)
		if err != nil || !ok || !cur.Enabled || cur.Paused {
			return err
		}
		c, ok, err := tx.GetCategory(q.CategoryID)
		if err != nil || !ok {
			return err
		}
		rows, err := tx.ListMemosIn(c.Repo, c.Name)
		if err != nil {
			return err
		}
		if rows, err = memoHoldInvalidRecipes(tx, cur, rows); err != nil {
			return err
		}
		pending := pendingOf(rows, memoRecipeEligible(cur, memoafter.EligibleIn(memoafter.TxLookup(tx, rows, now))), now)
		if open, _ := openState(cur, pending, now); !open || pending.Count == 0 {
			return nil
		}
		if held, err := autoHeld(tx, cur, now); err != nil || held != nil {
			return err
		}
		liveNow, err := tx.LiveQueueDeliveries(q.CategoryID)
		if err != nil || len(liveNow) == 0 || len(liveNow) < cur.MaxActive {
			return err
		}
		for _, d := range liveNow {
			if !settleNeedsAgent(d) {
				return nil
			}
		}
		// One wake per workspace in the guard time, whatever queue made it: the queues of a member
		// share one workspace, and two Control Planes may reach different queues at once.
		recent, err := tx.CountMemberWakesSince(store.DeliveryTS(now.Add(-memoSettleWakeEvery)))
		if err != nil || recent > 0 {
			return err
		}
		fires, err := tx.CountDeliveriesCreatedSince(q.CategoryID, store.DeliveryTS(now.Add(-memoFiresWindow)))
		if err != nil || fires >= memoQueueFiresPerDay(cur) {
			return err
		}
		record = true
		held = liveNow
		return tx.InsertDelivery(wakeRow)
	})
	if err != nil {
		log.Printf("memo queue: queue %s: record a wake: %v", q.CategoryID, err)
		return true
	}
	if !record {
		return true
	}
	detail := settleWakeDetail(q.CategoryID, held)
	r.auditSettleWake(ctx, res, q.CategoryID, detail)
	log.Printf("memo queue: waking workspace %s to settle: %s", res.WS.ContainerName, detail)
	// The wake itself runs in one of the tick's fire slots, not here: a cold start takes minutes
	// and the rest of the pass must not wait for it.
	r.wakeJobs = append(r.wakeJobs, func(ctx context.Context) {
		if err := r.wakeOnly(ctx, res); err != nil {
			log.Printf("memo queue: queue %s: wake to settle: %v", q.CategoryID, err)
		}
	})
	return true
}

// settleNeedsAgent reports whether a live delivery is one only a running Agent can settle: a
// sending one, an overdue one that waits for its retire, or one with a hand-back request that the
// last report saw nothing holding, or that no report was read for (the closes from the mirror
// leave it open: tickKept, closeIfDoneUnreported).
func settleNeedsAgent(d store.MemoDelivery) bool {
	switch {
	case d.State == store.DeliverySending:
		return true
	case d.State != store.DeliveryOpen:
		return false
	case d.OverdueAt != "" && d.RetiredAt == "":
		return true
	}
	// A request on a delivery that was never reported (the workspace stopped before the first read)
	// needs the running Agent too: closeIfDoneUnreported leaves it open.
	return d.DeferAt != "" && (!d.Reported || d.HeldBy == "")
}

// auditSettleWake writes the system's entry for a wake that was recorded (a request to start
// the workspace: the start itself runs later and may fail). It hangs on the
// recorded outcome, never on the attempt, so two Control Planes reaching the same queue write one
// entry. Best effort: a failed insert is logged and the wake still runs. The detail names the
// runs and why each one needed the wake, and carries no memo or instruction text.
func (r *QueueRunner) auditSettleWake(ctx context.Context, res *Workspace, queueID, detail string) {
	a := store.AuditLog{ID: store.NewID(), TenantID: res.MV.TenantID, ActorKind: "system", ActorID: "memo-queue",
		Action: "workspace.queue_settle_wake", Target: res.WS.ID, Detail: detail, At: store.NowTS()}
	if err := r.cp.Store().InsertAudit(context.WithoutCancel(ctx), a); err != nil {
		log.Printf("memo queue: queue %s: audit the wake to settle: %v", queueID, err)
	}
}

// settleWakeDetail names the queue and the runs that made a wake necessary, with the reason for
// each; it is shared by the audit entry and the log line.
func settleWakeDetail(queueID string, held []store.MemoDelivery) string {
	runs := make([]string, 0, len(held))
	for _, d := range held {
		why := "overdue and not yet retired"
		switch {
		case d.State == store.DeliverySending:
			why = "sending"
		case d.OverdueAt == "" && d.DeferAt != "":
			why = "a hand-back to settle"
		}
		runs = append(runs, d.ID+" ("+why+")")
	}
	return "queue " + queueID + "; runs: " + strings.Join(runs, ", ")
}

// wakeOnly brings a workspace up and waits for its Agent, for the settle pass of the next tick:
// the keep-alive is taken first, as a fire's wake does.
func (r *QueueRunner) wakeOnly(ctx context.Context, res *Workspace) error {
	release, err := r.cp.TrackConnection(ctx, res.WS.ID)
	if err != nil {
		return fmt.Errorf("keep-alive: %w", err)
	}
	r.waker.ScheduleRelease(release)
	if aerr := r.waker.StartUnattended(ctx, res); aerr != nil {
		return fmt.Errorf("wake: %s", aerr.Message)
	}
	return r.waker.AwaitAgentReady(ctx, res.RT)
}

// --- Why a queue with notes waiting starts nothing (issue #4257) ---------------------------------
//
// The reason is produced by the decision the dispatcher makes, not by a second copy of its rules:
// memoWaitingFor is the one function that says whether a queue may fire now, called by the
// dispatcher behind the membership lock (fireQueue) and by the list a member reads
// (memoQueueWaiting) with the same reads. Nothing is stored, so there is nothing to go stale when
// no Control Plane ticks, and a queue the dispatcher never looks at (the organisation's switch
// off, the category's own switch off) gets its reason by the same call.

// The reasons, in the order the checks are made: the first that holds is the one reported.
const (
	waitTenantOff      = "tenant_off"
	waitDisabled       = "disabled"
	waitNoReport       = "no_report"
	waitPaused         = "paused"
	waitWindowClosed   = "window_closed"
	waitBelowThreshold = "below_threshold"
	waitQuietMinute    = "quiet_minute"
	waitDailyCap       = "daily_cap"
	waitBackoff        = "backoff"
	waitUsageLimit     = "usage_limit"
	waitNoPlace        = "no_place"
	// waitNoRefs: every message waiting carries a reference and the Agent cannot show one.
	waitNoRefs = "no_references"
	// waitTidying: a tidy run of the member is in flight, and this queue neither tidies nor fires
	// until it ends.
	waitTidying = "tidying"
	// waitNoTidy: every message waiting is one a tidy run derived and the Agent cannot take it.
	waitNoTidy = "no_tidy"
	// waitPrerequisites: every message waiting waits for a prerequisite that is not satisfied yet.
	waitPrerequisites = "prerequisites"
	// waitDeferred: every message waiting was handed back by its run and waits for its not_before.
	waitDeferred = "deferred"
	// waitScheduled: every message waiting carries a start time that has not come yet.
	waitScheduled = "scheduled"
	// waitNothing is only ever a fireBlock: no message is waiting, so a press has nothing to take.
	waitNothing = "nothing_waiting"
)

// Waiting is "waiting" on the wire: why a queue with notes waiting starts nothing now.
// Until is RFC 3339 and only present when the dispatcher will really act then.
type Waiting struct {
	Reason string         `json:"reason"`
	Until  string         `json:"until,omitempty"`
	Detail *WaitingDetail `json:"detail,omitempty"`
}

// WaitingDetail holds what a reason adds: Needed and Waiting for below_threshold, AgentKind
// for usage_limit, By ("category" or "member") for no_place.
type WaitingDetail struct {
	Needed    int    `json:"needed,omitempty"`
	Waiting   int    `json:"waiting,omitempty"`
	AgentKind string `json:"agentKind,omitempty"`
	By        string `json:"by,omitempty"`
	RunLimit  int    `json:"runLimit,omitempty"`
	// Blocked is how many pending messages wait for their prerequisites, for below_threshold and
	// prerequisites.
	Blocked int `json:"blocked,omitempty"`
	// Deferred is how many pending messages wait for the time their run handed them back to, for
	// below_threshold, prerequisites and deferred.
	Deferred int `json:"deferred,omitempty"`
	// Scheduled is how many pending messages wait for their start time (and were not handed back),
	// for below_threshold, prerequisites, deferred and scheduled.
	Scheduled int `json:"scheduled,omitempty"`
}

// untilOf rounds a part of a second up: "until" is never earlier than the moment the dispatcher acts.
func untilOf(t time.Time) string {
	if t.Nanosecond() != 0 {
		t = t.Truncate(time.Second).Add(time.Second)
	}
	return t.UTC().Format(time.RFC3339)
}

// memoWaitInput is what memoWaitingFor reads besides the store.
type memoWaitInput struct {
	q        store.MemoQueue
	tenantOn bool
	now      time.Time
	// pending is read only when a threshold queue needs it, and at most once.
	pending func() (store.QueuePending, error)
	// skipNoReport leaves the stored no-report mark out: the dispatcher decides that one before
	// the lock, against the running workspace itself.
	skipNoReport bool
}

// memoWaitingFor says why the queue may not fire by itself now, nil when none of the rules holds
// (a lack of a place or a quota is then found by the claim, memoReserveAndClaim, and by
// memoPlaceTaken for the display). startDrain is openState's: a threshold queue begins to drain.
// Every check is a read, so their order changes which reason is reported and never whether
// the queue fires.
func memoWaitingFor(tx store.MemoWaitOps, in memoWaitInput) (w *Waiting, startDrain bool, err error) {
	q, now := in.q, in.now
	switch {
	case !in.tenantOn:
		return &Waiting{Reason: waitTenantOff}, false, nil
	case !q.Enabled:
		return &Waiting{Reason: waitDisabled}, false, nil
	case q.NoReportAt != "" && !in.skipNoReport:
		return &Waiting{Reason: waitNoReport}, false, nil
	case q.Paused:
		return &Waiting{Reason: waitPaused}, false, nil
	}
	var pending store.QueuePending
	if q.OpenCron == "" && q.OpenAfter > 0 && !q.Draining {
		if pending, err = in.pending(); err != nil {
			return nil, false, err
		}
	}
	open, start, why := openCheck(q, pending, now)
	if !open {
		return why, false, nil
	}
	fires, err := tx.CountDeliveriesCreatedSince(q.CategoryID, store.DeliveryTS(now.Add(-memoFiresWindow)))
	if err != nil {
		return nil, false, err
	}
	if limit := memoQueueFiresPerDay(q); fires >= limit {
		w := &Waiting{Reason: waitDailyCap}
		// The cap lifts when enough runs have left the 24 hours that fewer than the limit remain.
		at, ok, err := tx.NthOldestDeliverySince(q.CategoryID, store.DeliveryTS(now.Add(-memoFiresWindow)), fires-limit)
		if err != nil {
			return nil, false, err
		}
		if t, perr := time.Parse("2006-01-02T15:04:05.000000Z", at); ok && perr == nil {
			w.Until = untilOf(t.Add(memoFiresWindow))
		}
		return w, false, nil
	}
	held, err := autoHeld(tx, q, now)
	if err != nil || held != nil {
		return held, false, err
	}
	if q.Tidy {
		// One run at a time per member, across queues and across Control Planes (a unique index).
		if _, running, err := tx.RunningTidyRun(); err != nil || running {
			if err != nil {
				return nil, false, err
			}
			return &Waiting{Reason: waitTidying}, false, nil
		}
	}
	return nil, start, nil
}

// autoHeld says whether a fire by itself of the queue has to wait, from the stored state seen
// inside the transaction of the fire: a delivery of the queue closed as not sent lately (the
// back-off), or a session of the member waits for a usage limit under the queue's agent kind, in
// any session of any tree (the report's own list, not its strongest reason).
func autoHeld(tx store.MemoWaitOps, q store.MemoQueue, now time.Time) (*Waiting, error) {
	recent, err := tx.RecentQueueDeliveries(q.CategoryID, 8)
	if err != nil {
		return nil, err
	}
	if until, ok := notSentBackoff(recent); ok && now.Before(until) {
		return &Waiting{Reason: waitBackoff, Until: untilOf(until)}, nil
	}
	n, err := tx.CountLimitedDeliveries(agentkinds.InjectKind(q.AgentKind))
	if err != nil || n == 0 {
		return nil, err
	}
	return &Waiting{Reason: waitUsageLimit, Detail: &WaitingDetail{AgentKind: q.AgentKind}}, nil
}

// memoPlaceTaken says which limit leaves a queue without a place for a run, "" when it has one:
// "category" when the queue's own slots are taken, "member" when the member's queues together
// run the most there may be. The claim answers its refusals from the same function.
func memoPlaceTaken(q store.MemoQueue, capacity store.MemoRunCapacity) string {
	switch {
	case capacity.QueueOpen >= q.MaxActive:
		return "category"
	case capacity.Open >= capacity.Limit:
		return "member"
	}
	return ""
}

// memoQueueWaiting is the "waiting" of one queue as the member's list shows it: nil when
// nothing waits or a run can start.
func memoQueueWaiting(tx store.MemoWaitOps, q store.MemoQueue, tenantOn bool, pending store.QueuePending, now time.Time) (*Waiting, error) {
	if pending.Count == 0 {
		return nil, nil
	}
	w, _, err := memoWaitingFor(tx, memoWaitInput{q: q, tenantOn: tenantOn, now: now,
		pending: func() (store.QueuePending, error) { return pending, nil }})
	if err != nil || w != nil {
		return w, err
	}
	if w := memoNoneEligible(pending); w != nil {
		return w, nil
	}
	if q.NoRefsAt != "" && pending.Refs == pending.Eligible {
		return &Waiting{Reason: waitNoRefs}, nil
	}
	if q.NoTidyAt != "" && pending.Curators == pending.Eligible {
		return &Waiting{Reason: waitNoTidy}, nil
	}
	return memoPlaceWaiting(tx, q)
}

// memoNoneEligible is the reason when messages wait and none of them may be claimed now, nil
// otherwise: every one waits for a time (the earliest is when the dispatcher acts), deferred when
// any of them was handed back and scheduled when all carry a start time, or some wait for
// prerequisites and the detail counts each.
func memoNoneEligible(pending store.QueuePending) *Waiting {
	if pending.Eligible != 0 {
		return nil
	}
	timed := pending.Deferred + pending.Scheduled
	if timed == pending.Count {
		w := &Waiting{Reason: waitDeferred, Detail: &WaitingDetail{Deferred: pending.Deferred, Scheduled: pending.Scheduled}}
		if pending.Deferred == 0 {
			w.Reason = waitScheduled
		}
		if t, err := time.Parse("2006-01-02T15:04:05.000000Z", pending.NextAt); err == nil {
			w.Until = untilOf(t)
		}
		return w
	}
	return &Waiting{Reason: waitPrerequisites, Detail: &WaitingDetail{Blocked: pending.Count - timed, Deferred: pending.Deferred, Scheduled: pending.Scheduled}}
}

// memoPlaceWaiting is waitNoPlace when the queue has no slot for a run (its own or the member's),
// nil when it has one.
func memoPlaceWaiting(tx store.MemoWaitOps, q store.MemoQueue) (*Waiting, error) {
	capacity, err := tx.MemoRunCapacity(q.CategoryID)
	if err != nil {
		return nil, err
	}
	if by := memoPlaceTaken(q, capacity); by != "" {
		detail := &WaitingDetail{By: by}
		if by == "member" {
			detail.RunLimit = capacity.Limit
		}
		return &Waiting{Reason: waitNoPlace, Detail: detail}, nil
	}
	return nil, nil
}

// memoFireBlock is why a press of "Run now" would be refused, as far as the list can tell: nil
// when a press would claim something (waitNothing when no message waits). A press
// ignores the switch, the pause, the window and the caps that hold back a fire by itself, so only
// what the claim itself checks counts: no message may be claimed (memoNoneEligible) and no place
// for a run (memoPlaceWaiting). The claim stays the authority (the session quota is not read here).
func memoFireBlock(tx store.MemoWaitOps, q store.MemoQueue, pending store.QueuePending) (*Waiting, error) {
	if pending.Count == 0 {
		return &Waiting{Reason: waitNothing}, nil
	}
	if w := memoNoneEligible(pending); w != nil {
		return w, nil
	}
	return memoPlaceWaiting(tx, q)
}

// --- PR snapshots of prerequisites -------------------------------------------------------------
//
// The PR snapshot of a prerequisite's delivery (ADR 0137, addendum 2026-11-19, part A, step 2). A
// message that waits for another is satisfied only once every PR of the prerequisite's session is
// merged. The PR set is read from the running Agent (POST /memos/pr-snapshot), never from the
// session mirror: the mirror keeps a "no PR" for 10 minutes, loses archived sessions and is not
// refreshed by the dispatcher's wakes. The answer is kept on the delivery.
//
// The read is made by the settle pass, at most every 10 minutes per delivery, while a pending
// message waits for it and the workspace runs. When every pending message of an open queue waits
// on a snapshot alone and a slot is free, the dispatcher may wake a stopped workspace to read it:
// at most once an hour and 24 times a day per member, counted apart from the deliveries
// (memo_pr_wake), and never for a snapshot unchanged for 24 hours. Such a snapshot is told to the
// member once.

const (
	// memoPRSnapshotBudget bounds the pass that reads the snapshots, apart from the settle pass's
	// own budget, and memoPRSnapshotsPerTick how many it reads in a tick. memoPRSnapshotListPages
	// is the pages of due ones it looks at: those of a stopped workspace are passed over without a
	// read, and must not use up the tick's reads.
	memoPRSnapshotBudget    = 20 * time.Second
	memoPRSnapshotsPerTick  = 20
	memoPRSnapshotListPages = 10
	// memoPRSnapshotEvery is the least time between two reads of one delivery's snapshot.
	memoPRSnapshotEvery = 10 * time.Minute
	// memoPRCallWait is the wait for the Agent, within the pass's budget. The Agent bounds its
	// provider calls by the same time (prSnapshotCallTimeout).
	memoPRCallWait = 18 * time.Second
	// memoPRWakeEvery and memoPRWakesPerDay bound the wakes made only to read a snapshot, per
	// member (provisional, ADR 0137 addendum 2026-11-19).
	memoPRWakeEvery   = time.Hour
	memoPRWakesPerDay = 24
	// memoPRStaleAfter is how long a snapshot may stay unchanged before its wakes stop and the
	// member is told.
	memoPRStaleAfter = 24 * time.Hour
	// memoPRStaleKind is that notification.
	memoPRStaleKind = "memo-queue-pr-stale"
	// agentPRSnapshotHeader marks an answer of the Agent's snapshot handler: a 404 without it is a
	// route an older Agent lacks, or a proxy, and never "no such session".
	agentPRSnapshotHeader = "X-AF-PR-Snapshot"
	agentPRNoSession      = "pr_snapshot_no_session"
)

// memoPRSnapshotKey and memoPRSnapshotRequest are POST /memos/pr-snapshot's body.
type memoPRSnapshotKey struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	// URL is the page the snapshot holds: a forge's key does not name the base path on its host.
	URL string `json:"url,omitempty"`
}

type memoPRSnapshotRequest struct {
	Session string              `json:"session,omitempty"`
	Since   string              `json:"since"`
	PRs     []memoPRSnapshotKey `json:"prs,omitempty"`
	// Forges says this Control Plane takes GitLab and Gitea / Forgejo PRs in the answer. The Agent
	// leaves them out of a first read without it. An older Agent ignores it and names none.
	Forges bool `json:"forges,omitempty"`
}

// memoPRSnapshotReply is its 200. PRs is [] for "no PR, read after since".
type memoPRSnapshotReply struct {
	PRs    *[]memoafter.PR `json:"prs"`
	ReadAt string          `json:"readAt"`
}

// collectPRSnapshots reads the snapshots that are due: a pending message waits for them, they are
// not final, and they were not tried in the last 10 minutes. Only a running workspace whose Agent
// has the endpoint is asked; every other read decides nothing, and the dependent waits. The list
// is paged as collectAnswers pages its waited-for one: the members recorded as stopped whose
// runtime is stopped are left out from the first page, and any other member whose rows are left
// unstamped from the next pages; when those use up the pages or the budget, later ticks also go on
// from there (memoResume). The stopped-member look-up runs under memoStoppedLookupBudget
// before the pass's own budget (memoPRSnapshotBudget) starts; a background poll finds the left-out
// members that start meanwhile, and their rows are read before the next row.
func (r *QueueRunner) collectPRSnapshots(tick context.Context, views map[string]*memoMemberView, now time.Time) {
	r.prFailed = map[string]bool{}
	r.retry = nil
	read := 0
	before := store.DeliveryTS(now.Add(-memoPRSnapshotEvery))
	walk := memoWalk{from: r.prPlace.from()}
	after := walk.from
	var except memoExcept
	lctx, lcancel := context.WithTimeout(tick, memoStoppedLookupBudget)
	ms, err := r.cp.Store().ListPRSnapshotStoppedMembers(lctx, before, memoPRSnapshotListPages*memoPRSnapshotsListed)
	if err != nil {
		log.Printf("memo queue: list PR snapshots due of stopped members: %v", err)
	}
	stopped := r.memoLookUpStopped(lctx, ms)
	lcancel()
	ctx, cancel := context.WithTimeout(tick, memoPRSnapshotBudget)
	defer cancel()
	for _, m := range stopped {
		except.add(m)
	}
	watch := r.watchStarts(ctx, stopped)
	// started merges the rows of the members the poll saw running into the pages by their order.
	started := &memoStartedRows{
		watch:   watch,
		triedOf: func(d store.MemoDelivery) string { return d.PRTriedAt },
		fetch: func(m string) []store.MemoDelivery {
			if ctx.Err() != nil || read >= memoPRSnapshotsPerTick {
				return nil
			}
			if v, ok := views[m]; ok && (v == nil || !v.liveOK) {
				delete(views, m) // the tick's view is of the stopped workspace
			}
			ds, err := r.cp.Store().ListPRSnapshotsDue(ctx, before, nil, nil, m, memoPRSnapshotsPerTick-read)
			if err != nil {
				log.Printf("memo queue: list PR snapshots due of %s: %v", m, err)
			}
			return ds
		},
		read: func(ds []store.MemoDelivery) {
			r.readPRSnapshotsOf(ctx, views, ds, &read, &memoExcept{}, now, nil, nil)
		},
	}
	defer func() {
		watch.settle(ctx)
		started.before(nil)
	}()
	for p := 0; p < memoPRSnapshotListPages; p++ {
		if ctx.Err() != nil || read >= memoPRSnapshotsPerTick {
			break
		}
		ds, err := r.cp.Store().ListPRSnapshotsDue(ctx, before, after, except.ids, "", memoPRSnapshotsListed)
		if err != nil {
			log.Printf("memo queue: list PR snapshots due: %v", err)
			break
		}
		all := r.readPRSnapshotsOf(ctx, views, ds, &read, &except, now, started.before, &walk)
		if all && len(ds) < memoPRSnapshotsListed {
			walk.ended = true
			break
		}
		if len(ds) > 0 {
			after = &ds[len(ds)-1]
		}
	}
	r.prPlace.keep(walk, store.DeliveryTS(now), func(d store.MemoDelivery) string { return d.PRTriedAt })
}

// memoPRSnapshotsListed is a page of collectPRSnapshots' list. A variable only so a test can page
// with a handful of rows.
var memoPRSnapshotsListed = 200

// prView is the snapshot pass's view of a member. A member this pass resolved itself and could not
// resolve, or whose session list could not be read, is recorded in prFailed: the failure stays in
// the tick's views, so the pass asks the member once, and the answer pass resolves it again after
// its other rows instead of taking the failure for its own.
func (r *QueueRunner) prView(ctx context.Context, views map[string]*memoMemberView, membershipID string) *memoMemberView {
	_, had := views[membershipID]
	v := r.view(ctx, views, membershipID)
	if !had && (v == nil || (!v.liveOK && !v.mirrorOK)) {
		r.prFailed[membershipID] = true
	}
	return v
}

// readPRSnapshotsOf reads the snapshots of one page of collectPRSnapshots' list,
// adding to *read the reads made; pre, when set, runs before each row. walk, when set, records how
// far the rows were got through; false means the budget or the read bound ended them early.
func (r *QueueRunner) readPRSnapshotsOf(ctx context.Context, views map[string]*memoMemberView, ds []store.MemoDelivery, read *int, except *memoExcept, now time.Time, pre func(*store.MemoDelivery), walk *memoWalk) bool {
	for _, d := range ds {
		if pre != nil {
			pre(&d)
		}
		if ctx.Err() != nil || *read >= memoPRSnapshotsPerTick {
			return false
		}
		skipped := r.readPRSnapshotRow(ctx, views, d, read, except, now)
		if walk != nil {
			walk.skipped = walk.skipped || skipped
		}
		if !walk.past(ctx, d) {
			return false
		}
	}
	return true
}

// readPRSnapshotRow is readPRSnapshotsOf's work on one row. It answers whether the row was left
// unstamped as unreadable.
func (r *QueueRunner) readPRSnapshotRow(ctx context.Context, views map[string]*memoMemberView, d store.MemoDelivery, read *int, except *memoExcept, now time.Time) bool {
	if except.in[d.MembershipID] {
		return false
	}
	// Only a read that is made is stamped: a stamp on a stopped workspace's snapshot would keep
	// the wake made for it from being read for 10 minutes after the start.
	v := r.prView(ctx, views, d.MembershipID)
	if v == nil || !v.liveOK || !v.prs {
		except.add(d.MembershipID)
		return true
	}
	// Stamped before it is tried, as the first-turn pass stamps: the next tick goes on with
	// the ones this one did not reach.
	sctx, cancel := memoProgressCtx(ctx)
	err := r.cp.Store().MarkPRTried(sctx, d.ID, store.DeliveryTS(now))
	cancel()
	if err != nil {
		log.Printf("memo queue: delivery %s: stamp the PR snapshot tried: %v", d.ID, err)
	}
	*read++
	r.readPRSnapshot(ctx, v.res, d)
	return false
}

// readPRSnapshot asks the Agent for one delivery's snapshot and keeps the answer. The first read
// names the session; once a snapshot names PRs it is asked by their numbers, so the session may be
// archived or deleted meanwhile.
func (r *QueueRunner) readPRSnapshot(ctx context.Context, res *Workspace, d store.MemoDelivery) {
	req := memoPRSnapshotRequest{Since: d.ClosedAt}
	if d.PRState == store.PRStateWaiting {
		for _, p := range memoafter.ParseSnapshot(d.PRSnapshot) {
			req.PRs = append(req.PRs, memoPRSnapshotKey{Provider: p.Provider, Key: p.Key, URL: p.URL})
		}
	}
	if len(req.PRs) == 0 {
		if d.PRState != "" {
			return // a waiting snapshot that lists nothing cannot be: nothing is decided on it
		}
		req.Session = d.CurrentSession()
	}
	status, body, ok := r.askPRSnapshot(ctx, res, req)
	if !ok {
		return
	}
	at := store.DeliveryTS(time.Now())
	wctx, cancel := memoProgressCtx(ctx)
	defer cancel()
	switch {
	case status == http.StatusOK:
		var reply memoPRSnapshotReply
		if json.Unmarshal(body, &reply) != nil || reply.PRs == nil {
			return
		}
		prs := make([]memoafter.PR, 0, len(*reply.PRs))
		for _, p := range *reply.PRs {
			if (p.Provider != "github" && p.Provider != "bitbucket" && !memoref.IsForge(p.Provider)) || p.Key == "" {
				return // an answer this Control Plane cannot read decides nothing
			}
			prs = append(prs, memoafter.PR{Provider: p.Provider, Key: p.Key, State: p.State, URL: memoPRURL(p)})
		}
		if len(req.PRs) > 0 && len(prs) != len(req.PRs) {
			return // a read by number answers every PR it was asked, or nothing is kept
		}
		if _, err := r.cp.Store().RecordPRSnapshot(wctx, d.ID, memoafter.EncodeSnapshot(prs), memoafter.SnapshotState(prs), at); err != nil {
			log.Printf("memo queue: delivery %s: keep the PR snapshot: %v", d.ID, err)
		}
	case status == http.StatusNotFound && req.Session != "" && agentsession.ErrCode(body) == agentPRNoSession:
		// The session is gone before any snapshot was taken: it can never give one.
		if _, err := r.cp.Store().RecordPRGone(wctx, d.ID, at); err != nil {
			log.Printf("memo queue: delivery %s: keep the session gone: %v", d.ID, err)
		}
	}
}

// askPRSnapshot makes the call. ok is false for anything that is not an answer of the Agent's
// snapshot handler: a network error, a proxy, or an Agent without the route.
func (r *QueueRunner) askPRSnapshot(ctx context.Context, res *Workspace, req memoPRSnapshotRequest) (int, []byte, bool) {
	req.Forges = true
	b, err := json.Marshal(req)
	if err != nil {
		return 0, nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, memoPRCallWait)
	defer cancel()
	hreq, err := http.NewRequestWithContext(cctx, http.MethodPost, res.RT.Endpoint()+"/memos/pr-snapshot", bytes.NewReader(b))
	if err != nil {
		return 0, nil, false
	}
	hreq.Header.Set("Content-Type", "application/json")
	if res.RT.Token() != "" {
		hreq.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := r.cp.AgentClient().Do(hreq)
	if err != nil {
		return 0, nil, false
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.Header.Get(agentPRSnapshotHeader) != "1" {
		return 0, nil, false
	}
	return resp.StatusCode, body, true
}

// memoPRURL keeps a PR's URL only when it is a plain https URL of a host a PR comes from: for a
// forge, the page of its own key.
func memoPRURL(p memoafter.PR) string {
	u := p.URL
	if memoref.IsForge(p.Provider) {
		return memoref.ForgePage(p.Provider, p.Key, u)
	}
	for _, prefix := range []string{"https://github.com/", "https://bitbucket.org/"} {
		if strings.HasPrefix(u, prefix) && len(u) > len(prefix) && len(u) <= 400 {
			return u
		}
	}
	return ""
}

// memoPRWaitStale reports whether a snapshot has gone memoPRStaleAfter without a change while a
// message waited for it, counted from the latest of its last change (else the delivery's close)
// and waitSince, when the longest-waiting message that waits for it began to wait: a dependent
// added a day after its prerequisite closed has not waited a day. A stamp that cannot be read is
// stale: no wake is made on a doubt. base names the occurrence.
func memoPRWaitStale(d store.MemoDelivery, waitSince string, now time.Time) (stale bool, base string) {
	base = d.PRChangedAt
	if base == "" {
		base = d.ClosedAt
	}
	t, err := time.Parse(time.RFC3339Nano, base)
	if err != nil {
		return true, base
	}
	if w, werr := time.Parse(time.RFC3339Nano, waitSince); werr == nil && w.After(t) {
		t, base = w, store.DeliveryTS(w)
	}
	return now.Sub(t) > memoPRStaleAfter, base
}

// memoWaitStart is when a pending message began to wait: its release, else its creation.
func memoWaitStart(m store.Memo) string {
	if m.ReleasedAt != "" {
		return m.ReleasedAt
	}
	return m.CreatedAt
}

// earlierTS is the earlier of two stamps, either of which may be "".
func earlierTS(a, b string) string {
	ta, ea := time.Parse(time.RFC3339Nano, a)
	tb, eb := time.Parse(time.RFC3339Nano, b)
	switch {
	case ea != nil:
		return b
	case eb != nil || ta.Before(tb):
		return a
	}
	return b
}

// memoPRWaits is the deliveries the pending messages of rows wait for, taken from each message
// whose prerequisites that are not satisfied all wait on a read of a running Agent: reason pr
// (the PR snapshot) or answer (the last answer, issue #4876). Each message is judged on its own:
// one that waits on something else (a message that has not run, a first turn, a run still open)
// neither asks for a wake nor keeps one from the messages that do, so a chain A <- B <- C wakes
// for the read B waits for. ok is false when none waits on reads alone. An eligible message is
// left to the caller, which knows whether the queue would fire it.
//
// since is, per delivery, when the longest-waiting of those messages began to wait, and reading
// the messages that wait on reads alone.
func memoPRWaits(tx store.MemoTxOps, rows []store.Memo, now time.Time) (ds []store.MemoDelivery, since map[string]string, reading map[string]bool, ok bool, err error) {
	lk := memoafter.TxLookup(tx, rows, now)
	seen := map[string]bool{}
	since = map[string]string{}
	reading = map[string]bool{}
	for _, m := range rows {
		if m.State != store.MemoStatePending || m.SentAt != "" || m.SendToken != "" || m.DeliveryID != "" {
			continue
		}
		// A message handed back or carrying a start time waits for its time, not for a PR.
		if memoafter.Waits(m, now) {
			continue
		}
		items, err := memoafter.Status(m, lk)
		if err != nil {
			return nil, nil, nil, false, err
		}
		eligible, failed := memoafter.Verdict(items)
		if eligible || failed != nil {
			continue
		}
		var reads []memoafter.Item
		for _, it := range items {
			if it.State == memoafter.Satisfied {
				continue
			}
			if (it.Reason != memoafter.WhyPR && it.Reason != memoafter.WhyAnswer) || it.Delivery == "" {
				reads = nil
				break
			}
			reads = append(reads, it)
		}
		if len(reads) > 0 {
			reading[m.ID] = true
		}
		for _, it := range reads {
			since[it.Delivery] = earlierTS(since[it.Delivery], memoWaitStart(m))
			if seen[it.Delivery] {
				continue
			}
			seen[it.Delivery] = true
			d, found, err := lk.Delivery(it.Delivery)
			if err != nil || !found {
				return nil, nil, nil, false, err
			}
			ds = append(ds, d)
		}
	}
	return ds, since, reading, len(ds) > 0, nil
}

// prWake wakes the stopped workspace of an open queue whose pending messages all wait on PR
// snapshots or last answers (memoPRWaits), with a free slot, so that the next settle pass reads them. It reports whether a wake
// was recorded. The count is memo_pr_wake's: no delivery row is written, so neither the queue's
// fires of the day nor the settle wakes see it.
func (r *QueueRunner) prWake(ctx context.Context, views map[string]*memoMemberView, w *memoQueueWork, now time.Time) bool {
	q := w.q
	// An Agent found without the queue report could not fire the message once its PRs merged.
	// The queue's window and threshold are judged inside, against the messages the reads could
	// let run: a threshold the waiting messages would meet must not keep their reads from happening.
	if q.Paused || !q.Enabled || q.NoReportAt != "" || w.pending.Count == 0 {
		return false
	}
	v := r.viewOf(ctx, views, q.MembershipID)
	if v == nil || v.res.RT.State(ctx) != "stopped" {
		return false
	}
	var due []string
	wakeID := store.NewID()
	err := r.cp.Store().MemoTxSwitch(ctx, q.MembershipID, func(tx store.MemoTxOps) error {
		due = nil
		if on, err := tx.LockTenantSwitch(); err != nil || !on {
			return err
		}
		cur, ok, err := tx.GetQueue(q.CategoryID)
		if err != nil || !ok || !cur.Enabled || cur.Paused || cur.NoReportAt != "" {
			return err
		}
		c, ok, err := tx.GetCategory(q.CategoryID)
		if err != nil || !ok {
			return err
		}
		rows, err := tx.ListMemosIn(c.Repo, c.Name)
		if err != nil {
			return err
		}
		if rows, err = memoHoldInvalidRecipes(tx, cur, rows); err != nil {
			return err
		}
		eligible := memoRecipeEligible(cur, memoafter.EligibleIn(memoafter.TxLookup(tx, rows, now)))
		pending := pendingOf(rows, eligible, now)
		if pending.Count == 0 {
			return nil
		}
		if open, _ := openState(cur, pending, now); open && pending.Eligible > 0 {
			return nil // a message fires as things stand, and its fire starts the workspace
		}
		ds, since, reading, ok, err := memoPRWaits(tx, rows, now)
		if err != nil || !ok {
			return err
		}
		// As if every read answered for its messages: only the fire, later, counts what did.
		would := pendingOf(rows, func(m store.Memo) bool { return reading[m.ID] || eligible(m) }, now)
		if open, _ := openState(cur, would, now); !open {
			return nil
		}
		var fresh []string
		for _, d := range ds {
			if stale, _ := memoPRWaitStale(d, since[d.ID], now); !stale {
				fresh = append(fresh, d.ID)
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		// A wake is for a message that could fire once its prerequisites read merged: a slot, the
		// day's fires, a back-off and a usage limit would hold it anyway.
		capacity, err := tx.MemoRunCapacity(q.CategoryID)
		if err != nil || memoPlaceTaken(cur, capacity) != "" {
			return err
		}
		fires, err := tx.CountDeliveriesCreatedSince(q.CategoryID, store.DeliveryTS(now.Add(-memoFiresWindow)))
		if err != nil || fires >= memoQueueFiresPerDay(cur) {
			return err
		}
		if held, err := autoHeld(tx, cur, now); err != nil || held != nil {
			return err
		}
		// Per member: the queues of a member share one workspace.
		recent, err := tx.CountPRWakesSince(store.DeliveryTS(now.Add(-memoPRWakeEvery)))
		if err != nil || recent > 0 {
			return err
		}
		day, err := tx.CountPRWakesSince(store.DeliveryTS(now.Add(-memoFiresWindow)))
		if err != nil || day >= memoPRWakesPerDay {
			return err
		}
		if err := tx.InsertPRWake(wakeID, q.CategoryID, store.DeliveryTS(now)); err != nil {
			return err
		}
		due = fresh
		return nil
	})
	if err != nil {
		log.Printf("memo queue: queue %s: record a wake for PRs: %v", q.CategoryID, err)
		return false
	}
	if len(due) == 0 {
		return false
	}
	res := v.res
	detail := "queue " + q.CategoryID + "; runs whose PRs are read: " + strings.Join(due, ", ")
	a := store.AuditLog{ID: store.NewID(), TenantID: res.MV.TenantID, ActorKind: "system", ActorID: "memo-queue",
		Action: "workspace.queue_pr_wake", Target: res.WS.ID, Detail: detail, At: store.NowTS()}
	if err := r.cp.Store().InsertAudit(context.WithoutCancel(ctx), a); err != nil {
		log.Printf("memo queue: queue %s: audit the wake for PRs: %v", q.CategoryID, err)
	}
	log.Printf("memo queue: waking workspace %s to read PRs: %s", res.WS.ContainerName, detail)
	r.wakeJobs = append(r.wakeJobs, func(ctx context.Context) {
		if err := r.wakeOnly(ctx, res); err != nil {
			log.Printf("memo queue: queue %s: wake to read PRs: %v", q.CategoryID, err)
		}
	})
	return true
}

// notifyPRStale tells the member once about each prerequisite whose PR snapshot has gone 24 hours
// without a change while a message waits for it: its wakes have stopped, and a person may have to
// merge, close or step in. Told once per delivery and last change.
func (r *QueueRunner) notifyPRStale(ctx context.Context, q store.MemoQueue, blocked []memoafter.Blocked, now time.Time) {
	// The longest wait of any message for each delivery first: a message added later does not make
	// a wait younger.
	since := map[string]string{}
	for _, b := range blocked {
		for _, it := range b.Items {
			if it.Reason == memoafter.WhyPR && it.Delivery != "" {
				since[it.Delivery] = earlierTS(since[it.Delivery], memoWaitStart(b.Memo))
			}
		}
	}
	told := map[string]bool{}
	for _, b := range blocked {
		for _, it := range b.Items {
			if it.Reason != memoafter.WhyPR || it.Delivery == "" || told[it.Delivery] {
				continue
			}
			d, ok, err := r.cp.Store().GetMemoDelivery(ctx, it.Delivery)
			if err != nil || !ok || d.MembershipID != q.MembershipID {
				continue
			}
			stale, base := memoPRWaitStale(d, since[it.Delivery], now)
			if !stale {
				continue
			}
			told[it.Delivery] = true
			r.notifyQueueRow(ctx, q, memoPRStaleKind, "memo-pr-stale-"+d.ID+"-"+base,
				map[string]any{"memo_id": b.Memo.ID, "memo_label": memoafter.Label(b.Memo), "after": it.ID,
					"after_label": it.Label, "prs": it.PRs})
		}
	}
}
