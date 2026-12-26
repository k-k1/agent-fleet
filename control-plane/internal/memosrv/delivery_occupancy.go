package memosrv

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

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
