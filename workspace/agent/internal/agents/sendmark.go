package agents

import (
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// SendMark is what a driver holds between judging a queued input and writing it: nothing that a
// pause or a draft is judged from has been written since.
//
// A driver takes it before the queue judges (Commit, HeldBackNow), and asks Stands after the last
// thing that can wait, right before the bytes go. While it stands the input goes out as ever, a
// stop in that moment included. When it does not, nothing is written: the driver hands the input
// to PutBack and does not take it again before a SettleWait fires, and the queue's next judgement keeps
// it for a pause or ends it as refused for a lapsed draft. A change after the write is a change
// after the send.
//
// The member's own input without a draft is judged from nothing, so its mark always stands.
type SendMark struct {
	pause bool
	hold  HoldMark
	draft *sendgen.Mark
}

// MarkSend reads memory only, and so does Stands. The writes of other processes are not seen.
func MarkSend(in TurnInput) SendMark {
	m := SendMark{pause: in.Draft != nil || !in.Origin.IsMember(), hold: MarkHold()}
	if in.Draft != nil {
		d := sendgen.Now()
		m.draft = &d
	}
	return m
}

func (m SendMark) Stands() bool {
	return (!m.pause || m.hold.Stands()) && (m.draft == nil || m.draft.Stayed())
}

// Free says that m judges nothing, so it stands whatever happens: a driver can keep such an input
// on its path as it is.
func (m SendMark) Free() bool { return !m.pause && m.draft == nil }

func (m SendMark) underWay() bool {
	return m.pause && holdChanges.Load() != 0 || m.draft != nil && sendgen.UnderWay()
}

// whenSettled calls f, on a goroutine of its own, once no change m covers is under way: at once
// when none is. A writer ends its change with a deferred call, so one that fails or panics ends the
// wait too. A closed quit ends it without f.
func (m SendMark) whenSettled(quit <-chan struct{}, f func()) {
	go func() {
		for {
			next := sendgen.Changed() // before the look, so that an end after it wakes
			if !m.underWay() {
				break
			}
			select {
			case <-next:
			case <-quit:
				return
			}
		}
		f()
	}()
}

// SettleWait is a handle's one wait for the input PutBack returned to the head of its queue: one
// goroutine however often the pump finds the input still held. Every method is called with the
// handle's lock held.
type SettleWait struct {
	cur     *settling
	stopped bool
}

type settling struct {
	id    string
	quit  chan struct{}
	fired bool
}

// Start calls resume, with mu (the handle's lock) taken, once what m covers has settled, unless
// the wait was stopped or replaced by then.
func (w *SettleWait) Start(mu sync.Locker, id string, m SendMark, resume func()) {
	if !w.stopped && w.cur != nil && w.cur.id == id && !w.cur.fired {
		return
	}
	w.cancel()
	n := &settling{id: id, quit: make(chan struct{})}
	w.cur = n
	if w.stopped {
		return
	}
	m.whenSettled(n.quit, func() {
		mu.Lock()
		defer mu.Unlock()
		if w.cur != n || w.stopped {
			return
		}
		n.fired = true
		resume()
	})
}

// Stop is for a handle that goes: nothing resumes, and the input that waited is not taken again
// (Holds), so that it is left for the next start.
func (w *SettleWait) Stop() {
	w.stopped = true
	if w.cur != nil && !w.cur.fired {
		close(w.cur.quit)
		w.cur.fired = true // stopped holds it from here
	}
}

// Holds says that the input next in q is not to be taken: it waits for a change to be stored, or
// did when the handle was stopped. Taking it to judge it again would hold the handle's lock and the
// session's lease through whatever the judgement waits for.
func (w *SettleWait) Holds(q *TurnQueue) bool {
	return w.cur != nil && (w.stopped || !w.cur.fired) && len(q.queue) > 0 && q.queue[0].ClientMessageID == w.cur.id
}

// Gone ends the wait when the input it is for has left q, and reports that it did: what is behind
// it can go on at once.
func (w *SettleWait) Gone(q *TurnQueue) bool {
	if w.cur == nil || q.holds(w.cur.id) {
		return false
	}
	w.cancel()
	return true
}

// Spent reports, once, that the input a wait was for has left q without one: the judgement after
// the wait ended it, so a handle that still reads as queued has to be landed.
func (w *SettleWait) Spent(q *TurnQueue) bool {
	if w.stopped || w.cur == nil || !w.cur.fired || q.holds(w.cur.id) {
		return false
	}
	w.cur = nil
	return true
}

func (w *SettleWait) cancel() {
	if w.cur != nil && !w.cur.fired {
		close(w.cur.quit)
	}
	w.cur = nil
}

// PutBack takes back t, committed and not written because its mark did not stand. A stop of the
// member's cancels it; a handle that is detached drops it, as DropAll does a queued input;
// otherwise it goes back to the head of the queue to be judged again. back reports the last.
func (q *TurnQueue) PutBack(t *Taken, stopped, detached bool) (back bool) {
	switch {
	case t != q.head || t.phase != phaseCommitted:
		return false
	case stopped:
		q.Unsend(t, true)
		return false
	case detached:
		q.Drop(t)
		return false
	case t.In.onDisk && !heldExists(q.name, t.ID()):
		q.Settle(t) // a drop claimed it, and has reported it
		return false
	}
	return q.Requeue(t)
}
