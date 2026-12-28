package agents

import (
	"errors"
	"testing"
)

func TestRecentIDsAreBounded(t *testing.T) {
	var r RecentIDs
	for i := range recentIDsCap + 1 {
		r.Add("s", string(rune('A'+i)))
	}
	if r.Has("s", "A") || !r.Has("s", "B") || r.Has("s", "") || r.Has("other", "B") {
		t.Fatal("only the oldest id of this session should be gone")
	}
	r.Forget("s")
	if r.Has("s", "B") {
		t.Fatal("Forget kept an id")
	}
}

// Every way an input leaves a queue without running marks its id withdrawn, and nothing that
// may still run does.
func TestWithdrawnInputs(t *testing.T) {
	// Withdrawn is process-wide, so each case uses a session name of its own.
	queue := func(t *testing.T, name string, at LedgerPoint, ids ...string) *TurnQueue {
		t.Helper()
		q := newQ(t, at)
		q.name = name
		t.Cleanup(func() { Withdrawn.Forget(name) })
		for _, id := range ids {
			q.Accept(member(id))
		}
		return q
	}
	check := func(t *testing.T, q *TurnQueue, want map[string]bool) {
		t.Helper()
		for id, w := range want {
			if got := Withdrawn.Has(q.name, id); got != w {
				t.Errorf("Withdrawn(%s) = %t, want %t", id, got, w)
			}
		}
	}

	t.Run("remove", func(t *testing.T) {
		q := queue(t, "wd-remove", LedgerAtTake, "a", "b", "c")
		q.Take()
		if _, err := q.Remove("a"); err != nil { // the taken head
			t.Fatal(err)
		}
		if _, err := q.Remove("b"); err != nil {
			t.Fatal(err)
		}
		check(t, q, map[string]bool{"a": true, "b": true, "c": false})
	})
	t.Run("remove of a committed input", func(t *testing.T) {
		q := queue(t, "wd-committed", LedgerAtTake, "a")
		q.Commit(q.Take())
		if _, err := q.Remove("a"); !errors.Is(err, ErrAlreadyStarted) {
			t.Fatal(err)
		}
		q.DropAll()
		check(t, q, map[string]bool{"a": false})
	})
	t.Run("first stop before the send", func(t *testing.T) {
		q := queue(t, "wd-first", LedgerAtAccept, "a", "b")
		q.Take()
		q.Interrupt(InterruptOpts{}, false)
		check(t, q, map[string]bool{"a": true, "b": false})
	})
	t.Run("first stop of an untaken start", func(t *testing.T) {
		q := queue(t, "wd-untaken", LedgerAtAccept, "a", "b")
		q.Interrupt(InterruptOpts{}, false)
		check(t, q, map[string]bool{"a": true, "b": false})
	})
	t.Run("discard the queue", func(t *testing.T) {
		q := queue(t, "wd-discard", LedgerAtAccept, "a", "b")
		q.Take()
		q.Interrupt(InterruptOpts{DiscardQueue: true}, false)
		check(t, q, map[string]bool{"a": true, "b": true})
	})
	t.Run("stop of an input the runtime never got", func(t *testing.T) {
		q := queue(t, "wd-requeue", LedgerAtTake, "a", "b")
		head := q.Take()
		q.Commit(head)
		q.Interrupt(InterruptOpts{}, false)
		check(t, q, map[string]bool{"a": false}) // the runtime may still get it
		if q.Requeue(head) {
			t.Fatal("a stopped input was put back")
		}
		check(t, q, map[string]bool{"a": true, "b": false})
	})
	t.Run("requeue without a stop", func(t *testing.T) {
		q := queue(t, "wd-requeue-plain", LedgerAtTake, "a")
		head := q.Take()
		q.Commit(head)
		q.Requeue(head)
		check(t, q, map[string]bool{"a": false})
	})
	t.Run("teardown", func(t *testing.T) {
		q := queue(t, "wd-teardown", LedgerAtTake, "a", "b", "c")
		q.Take()
		q.steering = "c"
		q.DropAll()
		check(t, q, map[string]bool{"a": true, "b": true, "c": false})
	})
	t.Run("teardown keeps stored inputs", func(t *testing.T) {
		q := queue(t, "wd-stored", LedgerAtTake)
		q.PersistAllInputs()
		q.Accept(member("a"))
		q.Accept(member("b"))
		q.Take()
		q.DropAll()
		check(t, q, map[string]bool{"a": false, "b": false})
		// Archive and its likes discard the stored copy.
		DropHeld(q.name, DropArchived)
		check(t, q, map[string]bool{"a": true, "b": true})
	})
	t.Run("stored input removed without a runtime", func(t *testing.T) {
		q := queue(t, "wd-durable", LedgerAtTake)
		q.PersistAllInputs()
		q.Accept(member("a"))
		if _, err := RemoveDurableInput(q.name, "a", q.ledger); err != nil {
			t.Fatal(err)
		}
		check(t, q, map[string]bool{"a": true})
	})
	t.Run("cancelled but the file stays", func(t *testing.T) {
		q := queue(t, "wd-unlink", LedgerAtTake)
		q.PersistAllInputs()
		q.Accept(member("a"))
		q.Accept(member("b"))
		prev := removeCancelledHeldFile
		removeCancelledHeldFile = func(string) error { return errors.New("unlink failed") }
		defer func() { removeCancelledHeldFile = prev }()
		if _, err := q.Remove("a"); !errors.Is(err, ErrQueueStorage) {
			t.Fatal(err)
		}
		if _, err := RemoveDurableInput(q.name, "b", q.ledger); !errors.Is(err, ErrQueueStorage) {
			t.Fatal(err)
		}
		check(t, q, map[string]bool{"a": true, "b": true})
	})
}
