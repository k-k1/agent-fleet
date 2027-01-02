package agents

import "github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"

// SendMark is what a driver holds between judging a queued input and writing it: nothing that a
// pause or a draft is judged from has been written since.
//
// A driver takes it before the queue judges (Commit, HeldBackNow), and asks Stands after the last
// thing that can wait, right before the bytes go. While it stands the input goes out as ever, a
// stop in that moment included. When it does not, nothing is written: the driver hands the input
// to PutBack and does not take it again before WhenSettled, and the queue's next judgement keeps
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

func (m SendMark) underWay() bool {
	return m.pause && holdChanges.Load() != 0 || m.draft != nil && sendgen.UnderWay()
}

// WhenSettled calls f, on a goroutine of its own, once no change m covers is under way: at once
// when none is. f takes the driver's locks itself. A writer ends its change with a deferred call,
// so one that fails or panics ends the wait too.
func (m SendMark) WhenSettled(f func()) {
	go func() {
		for {
			next := sendgen.Changed() // before the look, so that an end after it wakes
			if !m.underWay() {
				break
			}
			<-next
		}
		f()
	}()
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
