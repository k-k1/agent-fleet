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
	// Question is the one Asking waits on, Turn the native id of the turn that left it.
	Question, Turn string
	// Unread: Asking, but whether there is a question could not be read (UnreadQuestion).
	Unread bool
	// Asking: the last of its turns left a question, and the answer or its turn is still to end.
	Asking bool
}

// FirstWork reads the work of sid's first instruction. The zero value: its first turn has no end yet.
// All of it comes from one read of the ledger, because a turn can end between two.
func FirstWork(sid string) WorkEnd {
	t, ok := firstTurns.Read(sid)
	switch {
	case !ok || t.Void || t.Unseen:
		return WorkEnd{Ended: true, Unseen: true}
	case !t.Done:
		return WorkEnd{}
	case t.Question != "":
		return WorkEnd{Asking: true, Question: t.Question, Turn: t.AskedTurn, Unread: t.Question == UnreadQuestion && !t.Answering}
	case t.LastEnd != "":
		return WorkEnd{Ended: true, Outcome: t.LastWay, At: t.LastEnd}
	}
	return WorkEnd{Ended: true, Outcome: t.Outcome, At: t.EndedAt}
}

// FirstWorkOpen reports whether the end of a turn of sid can still matter to its first work.
func FirstWorkOpen(sid string) bool {
	t, ok := firstTurns.Read(sid)
	return ok && !t.Void && (!t.Done || t.Question != "")
}

// followAnswer is noteTurnWrite for a ledger whose last turn left a question open. A turn that leaves
// a question is followed by the next one in the same way. An end counts only for the turn that took
// the answer: the one that asked can be told as ended again, also after the next has started.
func followAnswer(ledger fstore.Store[FirstTurn], sid string, t FirstTurn, s SessionStatus) {
	switch {
	case s.State == "working" && !t.Answering:
		if prev, had := Read(sid); had && prev.State != "idle" && !s.turnStart {
			return
		}
		t.Answering, t.AnswerTurn = true, s.PromptID
	case s.State == "working" && s.PromptID != "" && s.PromptID != t.AnswerTurn:
		// The start before it was the sender's own, without an id, or of a turn whose end nobody
		// saw (Esc fires no Stop).
		t.AnswerTurn = s.PromptID
	case s.TurnEnd:
		switch {
		case t.AnswerTurn != "":
			if s.endTurn != t.AnswerTurn {
				return
			}
		case s.endTurn != "" && s.endTurn == t.AskedTurn:
			// Told again. Without its question the turn went on behind a Stop that another hook
			// blocked, and has ended now.
			if t.Answering || s.leaves != "" {
				return
			}
		case !t.Answering:
			return
		}
		t.LastWay, t.LastEnd = t.outcomeOf(s.TurnEndReason), s.TurnEndAt
		if at, err := time.Parse(time.RFC3339Nano, s.TurnEndAt); err == nil {
			t.LastEnd = at.UTC().Format(time.RFC3339)
		}
		t.Question, t.AskedTurn = s.leaves, s.endTurn
		t.Answering, t.AnswerTurn, t.Interrupted = false, "", false
	default:
		return
	}
	_ = ledger.Write(sid, t)
}

// NoteIdleQuestion records which question sid waits on while no turn runs and no input is queued,
// "" for none. It is for what no turn's end tells: a question that was skipped, an answer that never
// reached the runtime, a turn that ended out of sight.
func NoteIdleQuestion(sid, question string) {
	noteQuestion(sid, func(t *FirstTurn) bool {
		if t.Question == question && !t.Answering {
			return false
		}
		t.Unseen = question == "" && t.Answering
		t.Question, t.Answering, t.AnswerTurn = question, false, ""
		return true
	})
}

// UnreadQuestion is EndedTurn.Question when it could not be read whether the turn left one.
// SettleUnread replaces it, as turn left it, once it can.
const UnreadQuestion = "unread"

func SettleUnread(sid, turn, question string) {
	noteQuestion(sid, func(t *FirstTurn) bool {
		if t.Question != UnreadQuestion || t.AskedTurn != turn || t.Answering {
			return false
		}
		t.Question = question
		return true
	})
}

// DropQuestion records that question, which sid was stopped with, is not going to be answered. A
// turn that already took an answer goes on, and so does the wait for another question. "": the id is
// not known.
func DropQuestion(sid, question string) {
	noteQuestion(sid, func(t *FirstTurn) bool {
		if t.Answering || question != "" && t.Question != question {
			return false
		}
		t.Question = ""
		return true
	})
}

// LoseQuestion records that the process sid's question waited in is gone, and the question with it.
func LoseQuestion(sid, question string) {
	noteQuestion(sid, func(t *FirstTurn) bool {
		if t.Question != question {
			return false
		}
		t.Question, t.Unseen = "", true
		return true
	})
}

func noteQuestion(sid string, change func(*FirstTurn) bool) {
	if t, ok := firstTurns.Read(sid); !ok || t.Question == "" || !change(&t) {
		return // read without the lock: nearly every call ends here
	}
	unlock, _ := lockSid(sid)
	defer unlock()
	if t, ok := firstTurns.Read(sid); ok && t.Question != "" && change(&t) {
		_ = firstTurns.Write(sid, t)
	}
}
