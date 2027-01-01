package agents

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
