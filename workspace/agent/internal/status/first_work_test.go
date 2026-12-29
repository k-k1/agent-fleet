package status

import (
	"testing"
	"time"
)

const asks = "call_1"

// asked is a session whose first turn ended with a question open.
func asked(t *testing.T, sid string) {
	t.Helper()
	armed(t, sid, false)
	PersistTurnStart(sid, "task")
	PersistEndedTurn(sid, "idle", EndedTurn{ManagedCompleted: true, Question: asks})
	if w := FirstWork(sid); !w.Asking || w.Ended {
		t.Fatalf("a question is open: %+v", w)
	}
	if ft, ok := ReadFirstTurn(sid); !ok || ft.Outcome != TurnOutcomeClean {
		t.Fatalf("the first turn's own end: %+v %v", ft, ok)
	}
}

func TestFirstWorkEndsWithTheTurnThatTakesTheAnswer(t *testing.T) {
	const sid = "work-answer"
	asked(t, sid)
	PersistTurnEnd(sid, "idle") // the end of the turn that asked, told twice
	if w := FirstWork(sid); !w.Asking {
		t.Errorf("after a repeated end: %+v", w)
	}
	for _, leaves := range []string{"call_2", ""} {
		PersistTurnStart(sid, "answer"+leaves)
		PersistRev(sid, "working")
		if w := FirstWork(sid); !w.Asking {
			t.Errorf("the answer is being worked on: %+v", w)
		}
		PersistEndedTurn(sid, "idle", EndedTurn{Reason: TurnEndReasonFailed, Question: leaves})
		if w := FirstWork(sid); w.Asking != (leaves != "") {
			t.Errorf("a turn that left %q: %+v", leaves, w)
		}
	}
	w := FirstWork(sid)
	if !w.Ended || w.Unseen || w.Outcome != TurnEndReasonFailed || w.At == "" {
		t.Errorf("the end is the last turn's: %+v", w)
	}
	PersistTurnStart(sid, "later")
	PersistTurnEnd(sid, "idle")
	Remove(sid)
	if got := FirstWork(sid); got != w {
		t.Errorf("a later turn changed it: %+v, was %+v", got, w)
	}
	if ft, _ := ReadFirstTurn(sid); ft.Outcome != TurnOutcomeClean {
		t.Errorf("a delivery is judged by its first turn alone: %+v", ft)
	}
}

func TestFirstWorkEndsWithoutAnAnswer(t *testing.T) {
	start := func(sid string) { PersistTurnStart(sid, "a") }
	for name, c := range map[string]struct {
		do   func(sid string)
		want WorkEnd
	}{
		"skipped":                     {func(sid string) { NoteIdleQuestion(sid, "") }, WorkEnd{Ended: true, Outcome: TurnOutcomeClean}},
		"another waits":               {func(sid string) { NoteIdleQuestion(sid, "call_2") }, WorkEnd{Asking: true, Question: "call_2"}},
		"the answer did not arrive":   {func(sid string) { start(sid); NoteIdleQuestion(sid, asks); NoteIdleQuestion(sid, "") }, WorkEnd{Ended: true, Outcome: TurnOutcomeClean}},
		"its turn ended out of sight": {func(sid string) { start(sid); NoteIdleQuestion(sid, "") }, WorkEnd{Ended: true, Unseen: true}},
		"stopped":                     {Remove, WorkEnd{Ended: true, Unseen: true}},
		"its turn was interrupted": {func(sid string) {
			start(sid)
			NoteFirstTurnCancelled(sid)
			PersistTurnEnd(sid, "idle")
		}, WorkEnd{Ended: true, Outcome: TurnEndReasonAborted}},
	} {
		t.Run(name, func(t *testing.T) {
			asked(t, "work-none")
			c.do("work-none")
			got := FirstWork("work-none")
			if (got.At != "") != (c.want.Ended && !c.want.Unseen) {
				t.Errorf("at %q", got.At)
			}
			got.At = ""
			if got != c.want {
				t.Errorf("%+v, want %+v", got, c.want)
			}
		})
	}
	const sid = "work-plain"
	armed(t, sid, false)
	PersistTurnStart(sid, "task")
	NoteIdleQuestion(sid, asks)
	if w := FirstWork(sid); w != (WorkEnd{}) || !FirstWorkOpen(sid) {
		t.Errorf("a first turn without an end: %+v", w)
	}
	PersistTurnEnd(sid, "idle")
	NoteIdleQuestion(sid, asks)
	if w := FirstWork(sid); !w.Ended || FirstWorkOpen(sid) {
		t.Errorf("a question of a later turn reopened it: %+v", w)
	}
}

// A question skipped after a second turn: the work ended as that turn did, not as the first.
func TestFirstWorkEndsAsItsLastTurnWhenTheNextQuestionIsSkipped(t *testing.T) {
	const sid = "work-second"
	asked(t, sid)
	first, _ := ReadFirstTurn(sid)
	time.Sleep(1100 * time.Millisecond) // ends are told in seconds
	PersistTurnStart(sid, "a")
	PersistEndedTurn(sid, "idle", EndedTurn{Reason: TurnEndReasonAborted, Question: "call_2"})
	NoteIdleQuestion(sid, "")
	if w := FirstWork(sid); !w.Ended || w.Unseen || w.Outcome != TurnEndReasonAborted || w.At <= first.EndedAt {
		t.Errorf("%+v, the first turn ended at %s", w, first.EndedAt)
	}
}

func TestFirstWorkTellsTheTurnsApart(t *testing.T) {
	const sid = "work-ids"
	armed(t, sid, false)
	PersistOpen(sid, "working", "t1")
	PersistEndedTurn(sid, "idle", EndedTurn{Question: asks, Turn: "t1"})
	PersistRev(sid, "working") // the sender's own write
	PersistEndedTurn(sid, "idle", EndedTurn{Turn: "t1"})
	if w := FirstWork(sid); !w.Asking {
		t.Errorf("the turn that asked ended again: %+v", w)
	}
	PersistOpen(sid, "working", "t2")
	for _, turn := range []string{"t1", "t0", ""} {
		PersistEndedTurn(sid, "idle", EndedTurn{Turn: turn})
		if w := FirstWork(sid); !w.Asking {
			t.Errorf("the end of turn %q: %+v", turn, w)
		}
	}
	DropQuestion(sid, asks)
	if w := FirstWork(sid); !w.Asking {
		t.Errorf("a card discarded after its answer: %+v", w)
	}
	PersistOpen(sid, "working", "t3") // t2 was cut short, which no hook told
	PersistEndedTurn(sid, "idle", EndedTurn{Turn: "t3"})
	if w := FirstWork(sid); !w.Ended || w.Unseen {
		t.Errorf("the end of the next turn: %+v", w)
	}
	asked(t, "work-drop")
	DropQuestion("work-drop", "call_0")
	if w := FirstWork("work-drop"); !w.Asking {
		t.Errorf("another question was discarded: %+v", w)
	}
	DropQuestion("work-drop", asks)
	if w := FirstWork("work-drop"); !w.Ended {
		t.Errorf("discarded: %+v", w)
	}
	asked(t, "work-lost")
	LoseQuestion("work-lost", "call_0")
	if w := FirstWork("work-lost"); !w.Asking {
		t.Errorf("an earlier question went with its process: %+v", w)
	}
	LoseQuestion("work-lost", asks)
	if w := FirstWork("work-lost"); !w.Unseen {
		t.Errorf("its process is gone: %+v", w)
	}
}

// Another Stop hook can block the end of the turn that asked: the same turn then goes on.
func TestFirstWorkOfATurnThatWentOnBehindItsStop(t *testing.T) {
	for name, answered := range map[string]bool{"it took the answer": true, "it dropped the question": false} {
		t.Run(name, func(t *testing.T) {
			const sid = "work-blocked"
			armed(t, sid, false)
			PersistOpen(sid, "working", "t1")
			PersistEndedTurn(sid, "idle", EndedTurn{Question: asks, Turn: "t1"})
			PersistEndedTurn(sid, "idle", EndedTurn{Question: asks, Turn: "t1"})
			if w := FirstWork(sid); !w.Asking {
				t.Errorf("told twice: %+v", w)
			}
			if answered {
				PersistOpen(sid, "working", "t1")
			}
			PersistEndedTurn(sid, "idle", EndedTurn{Turn: "t1"})
			if w := FirstWork(sid); !w.Ended || w.Unseen {
				t.Errorf("its last end: %+v", w)
			}
		})
	}
}

func TestSettleUnreadIsForTheTurnThatWasRead(t *testing.T) {
	const sid = "work-unread"
	armed(t, sid, false)
	PersistOpen(sid, "working", "t1")
	PersistEndedTurn(sid, "idle", EndedTurn{Question: UnreadQuestion, Turn: "t1"})
	SettleUnread(sid, "t0", "")
	if w := FirstWork(sid); !w.Unread {
		t.Errorf("read for another turn: %+v", w)
	}
	SettleUnread(sid, "t1", "")
	if w := FirstWork(sid); !w.Ended {
		t.Errorf("no question: %+v", w)
	}
}
