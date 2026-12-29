package status

import (
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

// The work a session was started for can outlast its first turn: a turn may end with a question
// open (codex's request_user_input_async), and the answer then starts another one. The first
// turn's ledger goes on through the turns that end so, until one leaves no question. Done, Outcome
// and EndedAt stay the first turn's, because a queue delivery is judged by that turn alone.

// WorkEnd is how the work of the first instruction stands.
type WorkEnd struct {
	Ended bool
	// Unseen: it is over and how it ended is not known.
	Unseen      bool
	Outcome, At string
	// Asking: the last of its turns left a question, and the answer or its turn is still to end.
	Asking bool
}

// FirstWork reads the work of sid's first instruction. The zero value: its first turn has no end.
func FirstWork(sid string) WorkEnd {
	t, ok := ReadFirstTurn(sid)
	switch {
	case !ok:
		return WorkEnd{}
	case t.Question != "":
		return WorkEnd{Asking: true}
	case t.Unseen:
		return WorkEnd{Ended: true, Unseen: true}
	case t.LastEnd != "":
		return WorkEnd{Ended: true, Outcome: t.LastWay, At: t.LastEnd}
	}
	return WorkEnd{Ended: true, Outcome: t.Outcome, At: t.EndedAt}
}

// followAnswer is noteTurnWrite for a ledger whose last turn left a question open. An end with no
// start behind it is that turn's own, told again. A turn that leaves a question is followed by the
// next one in the same way.
func followAnswer(ledger fstore.Store[FirstTurn], sid string, t FirstTurn, s SessionStatus) {
	switch {
	case s.State == "working" && !t.Answering:
		if prev, had := Read(sid); had && prev.State != "idle" && !s.turnStart {
			return
		}
		t.Answering = true
	case s.TurnEnd && t.Answering:
		if t.Question = s.leaves; t.Question == "" {
			t.LastWay, t.LastEnd = t.outcomeOf(s.TurnEndReason), s.TurnEndAt
			if at, err := time.Parse(time.RFC3339Nano, s.TurnEndAt); err == nil {
				t.LastEnd = at.UTC().Format(time.RFC3339)
			}
		}
		t.Answering, t.Interrupted = false, false
	default:
		return
	}
	_ = ledger.Write(sid, t)
}

// NoteIdleQuestion records which question sid waits on while no turn runs and no input is queued,
// "" for none. It is for what no turn's end tells: a question that was skipped, an answer that never
// reached the runtime, a turn that ended out of sight.
func NoteIdleQuestion(sid, question string) {
	if t, ok := firstTurns.Read(sid); !ok || t.Question == "" || t.Question == question && !t.Answering {
		return // read without the lock: nearly every call ends here
	}
	unlock, _ := lockSid(sid)
	defer unlock()
	t, ok := firstTurns.Read(sid)
	if !ok || t.Question == "" {
		return
	}
	t.Unseen = question == "" && t.Answering
	t.Question, t.Answering = question, false
	_ = firstTurns.Write(sid, t)
}
