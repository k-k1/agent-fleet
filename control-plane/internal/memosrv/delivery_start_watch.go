package memosrv

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// memoStartPollEvery is the pause between two rounds of the background poll for started members.
// A variable only so a test can shorten it.
var memoStartPollEvery = 250 * time.Millisecond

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
