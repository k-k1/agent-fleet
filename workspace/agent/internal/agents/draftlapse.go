package agents

import (
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// A first prompt drafted by the Assistant (ADR 0159 decision 7) may become a turn only while what it
// was drafted from is unchanged. It is judged where a pause is (TurnQueue.heldBack), so that every
// path that sends queued input asks it; a pause keeps the input for later, a lapsed draft ends it as
// refused.

// DraftRef names the Assistant's proposal a text was drafted from.
type DraftRef struct {
	Message string `json:"message"`
	Key     string `json:"key"`
}

// DraftHolds says whether the draft still holds. Set at init by the session layer; unset, none
// does. It is asked under a driver's handle lock and reads the secrets store, so a caller that
// holds that store's lock judges first (TurnQueue.JudgeDraftAhead).
var DraftHolds func(message, key string) bool

func (in TurnInput) lapsed() bool {
	switch {
	case in.Draft == nil:
		return false
	case in.judged != nil:
		return *in.judged
	}
	return DraftHolds == nil || !DraftHolds(in.Draft.Message, in.Draft.Key)
}

// SendMark is what a driver holds between judging a queued input and writing it: nothing that a
// pause or a draft is judged from has been written since.
//
// A driver takes it before the queue judges (Commit, HeldBackNow), and asks Stands after the last
// thing that can wait, right before the bytes go, with the lock of that write held where there is
// one. When it does not stand, nothing is written: the input goes back to the queue, whose next
// judgement keeps it for a pause and ends it as refused for a lapsed draft. A change after that
// point is a change after the send.
type SendMark struct {
	hold  HoldMark
	draft func() bool
}

// MarkSend reads memory only, and so does Stands.
func MarkSend(in TurnInput) SendMark {
	m := SendMark{hold: MarkHold()}
	if in.Draft != nil {
		m.draft = sendgen.Now().Stayed
	}
	return m
}

func (m SendMark) Stands() bool { return m.hold.Stands() && (m.draft == nil || m.draft()) }

// SendRetry is what a driver waits before it puts back an input whose mark did not stand, so that a
// change still being stored is not asked about in a loop.
const SendRetry = 10 * time.Millisecond

// JudgeDraftAhead asks about t's draft now and answers that to every question until done is
// called. Both run under the driver's handle lock.
func (q *TurnQueue) JudgeDraftAhead(t *Taken) (done func()) {
	if t.In.Draft == nil {
		return func() {}
	}
	lapsed := t.In.lapsed()
	t.In.judged = &lapsed
	return func() { t.In.judged = nil }
}

// refuse ends a lapsed draft's input: nothing sends it, and its session is told it never went.
func (q *TurnQueue) refuse(in TurnInput) {
	if !q.releaseInput(in) {
		return // a drop claimed it, and has reported it
	}
	in.onDisk = false
	delete(q.recorded, in.ClientMessageID)
	q.noteDropped(in)
}
