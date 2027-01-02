package agents

import "testing"

func drafted(id string) TurnInput {
	in := member(id)
	in.Draft = &DraftRef{Message: "m1", Key: "k1"}
	return in
}

// draftFake makes DraftHolds answer *holds, and collects what is reported as never sent.
func draftFake(t *testing.T) (holds *bool, unsent *[]string) {
	t.Helper()
	wasHolds, wasNot := DraftHolds, OnInputNotTaken
	t.Cleanup(func() { DraftHolds, OnInputNotTaken = wasHolds, wasNot })
	holds, unsent = new(bool), new([]string)
	*holds = true
	DraftHolds = func(string, string) bool { return *holds }
	OnInputNotTaken = func(_, id string, never bool) {
		if never {
			*unsent = append(*unsent, id)
		}
	}
	return holds, unsent
}

// A drafted input that waits behind a turn is judged again as it leaves the queue; a lapsed one is
// removed as refused, and the next one runs.
func TestALapsedDraftNeverLeavesTheQueue(t *testing.T) {
	for _, persist := range []bool{false, true} {
		for _, at := range []string{"take", "commit"} {
			q := newQ(t, LedgerAtTake)
			if persist {
				q.PersistAllInputs()
			}
			holds, unsent := draftFake(t)
			q.Accept(drafted("cm_draft_" + at))
			q.Accept(member("cm_next_" + at))
			if persist {
				if got := loadHeld(q.name); len(got) != 2 || restoredInput(got[0]).Draft == nil {
					t.Fatalf("the saved input forgot its draft: %+v", got)
				}
			}
			var head *Taken
			if at == "take" {
				*holds = false
				head = q.Take()
			} else {
				head = q.Take()
				*holds = false
				if q.Commit(head) {
					t.Fatal("committed a lapsed draft")
				}
				head = q.Take()
			}
			if head == nil || head.ID() != "cm_next_"+at {
				t.Fatalf("%s: head %+v", at, head)
			}
			if len(*unsent) != 1 || (*unsent)[0] != "cm_draft_"+at || q.Len() != 0 {
				t.Errorf("%s persist=%v: unsent %v, %d queued", at, persist, *unsent, q.Len())
			}
			if persist && heldExists(q.name, "cm_draft_"+at) {
				t.Errorf("%s: the refused input is still saved", at)
			}
		}
	}
}

func TestADraftJudgedAheadIsNotAskedAgain(t *testing.T) {
	q := newQ(t, LedgerAtTake)
	holds, _ := draftFake(t)
	q.Accept(drafted("cm_ahead"))
	head := q.Take()
	done := q.JudgeDraftAhead(head)
	*holds = false
	if q.HeldBackNow(head.In) {
		t.Error("asked again")
	}
	done()
	if !q.HeldBackNow(head.In) {
		t.Error("not asked afterwards")
	}
}
