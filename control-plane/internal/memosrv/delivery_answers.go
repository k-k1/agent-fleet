package memosrv

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoafter"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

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
