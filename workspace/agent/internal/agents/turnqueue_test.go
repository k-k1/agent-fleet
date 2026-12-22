package agents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

func member(id string) TurnInput {
	return TurnInput{Prompt: "member " + id, ClientMessageID: id, Origin: Origin{Kind: OriginMember}}
}

func peer(id string) TurnInput {
	return TurnInput{Prompt: "peer " + id, ClientMessageID: id, Origin: Origin{Kind: OriginPeer, From: "other"}}
}

func newQ(t *testing.T, at LedgerPoint) *TurnQueue {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // the ledger writes under HOME
	q := NewTurnQueue("tq", NewMsgLedger("tq-ledger"), at)
	q.now = func() time.Time { return time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC) }
	return q
}

func TestDurableCancellationKeepsAnInputWhenUnlinkFails(t *testing.T) {
	for _, discard := range []bool{false, true} {
		t.Run(fmt.Sprintf("discard=%t", discard), func(t *testing.T) {
			q := newQ(t, LedgerAtTake)
			q.PersistAllInputs()
			id, _ := q.Accept(member("cm_durable"))
			path := heldFile(q.name, id)
			original := filepath.Join(t.TempDir(), "input.json")
			if err := os.Rename(path, original); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "kept"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			if discard {
				out := q.Interrupt(InterruptOpts{DiscardQueue: true}, false)
				if !errors.Is(out.Err, ErrQueueStorage) || out.Result.Discard != nil {
					t.Fatalf("discard was acknowledged before unlink: %+v", out)
				}
			} else if _, err := q.Remove(id); !errors.Is(err, ErrQueueStorage) {
				t.Fatalf("remove error = %v", err)
			}
			if items := q.Items(); len(items) != 1 || items[0].ID != id {
				t.Fatalf("failed cancellation lost the queued input: %+v", items)
			}
			if err := os.Remove(filepath.Join(path, "kept")); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(original, path); err != nil {
				t.Fatal(err)
			}
			if _, err := q.Remove(id); err != nil || HeldWaiting(q.name, id) || len(q.Items()) != 0 {
				t.Fatalf("retry did not remove input from memory and disk: %v", err)
			}
		})
	}
}

func TestDurableStopCancelsCommittedButUnwrittenInput(t *testing.T) {
	q := newQ(t, LedgerAtTake)
	q.PersistAllInputs()
	id, _ := q.Accept(member("cm_durable"))
	head := q.Take()
	if !q.CommitDurableStart(head, &UnconfirmedStart{SessionID: "pi", CommandID: id}) {
		t.Fatal("could not take the durable input")
	}
	if out := q.Interrupt(InterruptOpts{}, true); out.Head != HeadStopPending || out.Err != nil {
		t.Fatalf("stop did not reach the committed input: %+v", out)
	}
	if requeued, cancelled, err := q.RequeueDurableStart(head); err != nil || requeued || !cancelled || HeldWaiting(q.name, id) || len(q.Items()) != 0 {
		t.Fatalf("stopped input could be dispatched after a restart: %v", err)
	}
}

func TestDurableCancellationSurvivesAnIDLedgerWriteFailure(t *testing.T) {
	q := newQ(t, LedgerAtTake)
	q.PersistAllInputs()
	in := member("cm_removed")
	id, _ := q.Accept(in)
	staging := filepath.Join(q.ledger.files.Dir(), fstore.StagingSubdir)
	if err := os.MkdirAll(filepath.Dir(staging), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staging, nil, 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := q.Remove(id); !errors.Is(err, ErrQueueStorage) {
		t.Fatalf("remove with an unavailable ID ledger: %v", err)
	}
	if items := DurableQueueItems(q.name); len(items) != 1 || items[0].State != EntryCancelPending {
		t.Fatalf("no durable cancellation evidence: %+v", items)
	}
	DropHeld(q.name, DropArchived)
	DropHeld(q.name, DropRecreated)
	DropHeld(q.name, DropTrashed)
	SweepHeld()
	if !HeldWaiting(q.name, id) {
		t.Fatal("a restorable slot lost its cancellation marker")
	}
	afterRestart := NewTurnQueue(q.name, q.ledger, LedgerAtTake)
	afterRestart.PersistAllInputs()
	if _, duplicate := afterRestart.Accept(in); !duplicate {
		t.Fatal("a resend replaced the cancellation marker")
	}
	if afterRestart.Take() != nil {
		t.Fatal("a cancellation marker was restored as a prompt")
	}

	if err := os.Remove(staging); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveDurableInput(q.name, id, q.ledger); err != nil {
		t.Fatalf("retrying the cancellation: %v", err)
	}
	if HeldWaiting(q.name, id) || !q.ledger.Seen(q.name, id) {
		t.Fatal("retry did not finish the cancellation in the ledger and spool")
	}
	if _, duplicate := afterRestart.Accept(in); !duplicate {
		t.Fatal("a resend passed after the cancellation marker was cleaned up")
	}
}

func TestDurableStopKeepsAnUnwrittenCancellationPendingWhenUnlinkFails(t *testing.T) {
	q := newQ(t, LedgerAtTake)
	q.PersistAllInputs()
	id, _ := q.Accept(member("cm_stopped"))
	next, _ := q.Accept(member("cm_next"))
	head := q.Take()
	if !q.CommitDurableStart(head, &UnconfirmedStart{SessionID: "pi", CommandID: id}) {
		t.Fatal("could not take the durable input")
	}
	if out := q.Interrupt(InterruptOpts{}, true); out.Head != HeadStopPending || out.Err != nil {
		t.Fatalf("stop did not reach the committed input: %+v", out)
	}
	remove := removeCancelledHeldFile
	removeCancelledHeldFile = func(path string) error {
		if path == heldFile(q.name, id) {
			return os.ErrPermission
		}
		return remove(path)
	}
	t.Cleanup(func() { removeCancelledHeldFile = remove })
	if requeued, cancelled, err := q.RequeueDurableStart(head); requeued || !cancelled || !errors.Is(err, ErrQueueStorage) {
		t.Fatalf("unlink failure was lost: requeued=%v, cancelled=%v, err=%v", requeued, cancelled, err)
	}
	items := DurableQueueItems(q.name)
	if len(items) != 2 || items[0].ID != id || items[0].State != EntryCancelPending {
		t.Fatalf("unwritten stop did not stay removable: %+v", items)
	}
	if pending := q.Take(); pending == nil || pending.ID() != next {
		t.Fatalf("cleanup blocked the following input: %+v", pending)
	}
	removeCancelledHeldFile = remove
	if _, err := RemoveDurableInput(q.name, id, q.ledger); err != nil {
		t.Fatalf("retrying the unlink: %v", err)
	}
}

func TestDurableFirstStopContinuesAfterCancellationCleanupFails(t *testing.T) {
	for _, taken := range []bool{false, true} {
		t.Run(fmt.Sprintf("taken=%t", taken), func(t *testing.T) {
			q := newQ(t, LedgerAtTake)
			q.PersistAllInputs()
			id, _ := q.Accept(member("cm_stopped"))
			next, _ := q.Accept(member("cm_next"))
			var head *Taken
			if taken {
				head = q.Take()
			}
			remove := removeCancelledHeldFile
			removeCancelledHeldFile = func(string) error { return os.ErrPermission }
			t.Cleanup(func() { removeCancelledHeldFile = remove })
			out := q.Interrupt(InterruptOpts{}, taken)
			if out.PauseQueue || out.Head != HeadCancelled || !errors.Is(out.Err, ErrQueueStorage) {
				t.Fatalf("stop did not distinguish cleanup from cancellation: %+v", out)
			}
			if head != nil {
				if requeued, cancelled, err := q.RequeueDurableStart(head); requeued || !cancelled || err != nil {
					t.Fatalf("the pump cannot advance after the cancelled take: requeued=%v cancelled=%v err=%v",
						requeued, cancelled, err)
				}
			}
			if after := q.Take(); after == nil || after.ID() != next {
				t.Fatalf("the next input was held behind the cancelled one: %+v", after)
			}
			if items := DurableQueueItems(q.name); len(items) != 2 || items[0].ID != id || items[0].State != EntryCancelPending {
				t.Fatalf("removal cannot be retried from the saved queue: %+v", items)
			}
			PurgeHeld(q.name)
			if HeldWaiting(q.name, id) {
				t.Fatal("permanent purge kept the cancelled input")
			}
		})
	}
}

// running takes the head and walks it to received, as a pump whose turn has started would.
func running(t *testing.T, q *TurnQueue) *Taken {
	t.Helper()
	h := q.Take()
	if h == nil {
		t.Fatal("nothing to take")
	}
	if !q.Commit(h) {
		t.Fatal("commit refused")
	}
	if q.Received(h) {
		t.Fatal("a stop was pending on a fresh turn")
	}
	return h
}

func ids(items []QueueItem) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

func sameIDs(t *testing.T, what string, got []QueueItem, want ...string) {
	t.Helper()
	if fmt.Sprint(ids(got)) != fmt.Sprint(want) {
		t.Fatalf("%s = %v, want %v", what, ids(got), want)
	}
}

// Decision 1: a first stop ends the running turn and the queue continues, in order.
func TestFirstStopStopsTheTurnAndTheQueueContinues(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	a := running(t, q)
	q.Accept(member("b"))
	q.Accept(peer("c"))

	out := q.Interrupt(InterruptOpts{}, true)
	if out.Result.Stop != StopFirst || out.Head != HeadStopNow || out.Result.Discard != nil {
		t.Fatalf("first stop = %+v", out)
	}
	if !q.Episode() {
		t.Fatal("a first stop that leaves input queued opens no episode")
	}
	sameIDs(t, "queue after a first stop", q.Items(), "b", "c")

	q.Settle(a)
	if !q.Episode() {
		t.Fatal("the episode ended while input was still queued")
	}
	b := running(t, q)
	if b.ID() != "b" {
		t.Fatalf("next = %s, want b", b.ID())
	}
	q.Settle(b)
	c := running(t, q)
	q.Settle(c)
	if q.Episode() {
		t.Fatal("the episode outlived the last turn it started")
	}
	if out := q.Interrupt(InterruptOpts{}, true); out.Result.Stop != StopFirst {
		t.Fatalf("a stop after the episode = %s, want first", out.Result.Stop)
	}
}

// A first stop with nothing queued opens no episode: the next stop is a first stop again.
func TestFirstStopWithNothingQueuedOpensNoEpisode(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	running(t, q)
	q.Interrupt(InterruptOpts{}, true)
	if q.Episode() {
		t.Fatal("episode opened with an empty queue")
	}
	if out := q.Interrupt(InterruptOpts{}, true); out.Result.Stop != StopFirst {
		t.Fatalf("second press with nothing queued = %s, want first", out.Result.Stop)
	}
}

// Decision 2: any stop in the episode stops what runs and discards the rest, peers included,
// and the discard is kept for return.
func TestSecondStopDiscardsTheRestAndKeepsIt(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	a := running(t, q)
	q.Accept(member("b"))
	q.Accept(peer("c"))
	q.Accept(member("d"))
	q.Interrupt(InterruptOpts{}, true)
	q.Settle(a)
	b := running(t, q) // the continued turn runs for a while; the member stops it

	out := q.Interrupt(InterruptOpts{}, true)
	if out.Result.Stop != StopSecond || out.Head != HeadStopNow {
		t.Fatalf("second stop = %+v", out)
	}
	d := out.Result.Discard
	if d == nil || d.Reason != DiscardSecondStop || d.At != "2026-09-30T12:00:00Z" {
		t.Fatalf("discard = %+v", d)
	}
	sameIDs(t, "discarded", d.Items, "c", "d")
	if d.Items[0].Origin.Kind != OriginPeer || d.Items[0].State != "" {
		t.Fatalf("discarded peer item = %+v", d.Items[0])
	}
	if q.Episode() || q.Len() != 0 {
		t.Fatalf("after a second stop: episode=%v len=%d", q.Episode(), q.Len())
	}
	sameIDs(t, "kept discards", q.Discards()[0].Items, "c", "d")
	q.Settle(b)
	if out := q.Interrupt(InterruptOpts{}, true); out.Result.Stop != StopFirst {
		t.Fatalf("the stop after a second stop = %s, want first", out.Result.Stop)
	}
}

// Decision 2: the episode is the driver's own field. New member input ends it; a peer's,
// an operator's or a resend does not.
func TestEpisodeEndsOnNewMemberInputOnly(t *testing.T) {
	for _, at := range []LedgerPoint{LedgerAtAccept, LedgerAtTake} {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			q := newQ(t, at)
			q.Accept(member("a"))
			running(t, q)
			q.Accept(member("b"))
			q.Interrupt(InterruptOpts{}, true)

			q.Accept(peer("p"))
			q.Accept(TurnInput{Prompt: "x", ClientMessageID: "o", Origin: Origin{Kind: OriginOperator}})
			q.Accept(TurnInput{Prompt: "x", ClientMessageID: "u"}) // unset origin
			if _, dup := q.Accept(member("b")); !dup || q.Len() != 4 {
				t.Fatalf("resend dup = %v", dup)
			}
			if !q.Episode() {
				t.Fatal("non-member input or a resend ended the episode")
			}
			q.Accept(member("new"))
			if q.Episode() {
				t.Fatal("new member input left the episode open")
			}
			for _, k := range []string{OriginDiscord, OriginSlack} {
				q.Interrupt(InterruptOpts{}, true) // reopen: the queue is not empty
				if !q.Episode() {
					t.Fatal("episode did not reopen")
				}
				q.Accept(TurnInput{Prompt: "x", ClientMessageID: "br-" + k, Origin: Origin{Kind: k}})
				if q.Episode() {
					t.Fatalf("%s input is member input and must end the episode", k)
				}
			}
		})
	}
}

// On LedgerAtTake the ledger is recorded when the pump takes an entry, so an accept-time
// resend check has to look both at the ledger and at the queue — without recording.
func TestLedgerAtTakeResendCheckRecordsNothing(t *testing.T) {
	q := newQ(t, LedgerAtTake)
	q.Accept(member("a"))
	if q.ledger.Seen("tq", "a") {
		t.Fatal("accept recorded the ledger on LedgerAtTake")
	}
	a := running(t, q)
	if !q.ledger.Seen("tq", "a") {
		t.Fatal("take did not record the ledger")
	}
	q.Settle(a)
	q.Accept(member("a")) // a resend of something already started
	if h := q.Take(); h != nil {
		t.Fatalf("a resend was taken: %s", h.ID())
	}
}

func TestLedgerAtAcceptDropsResend(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	if _, dup := q.Accept(member("a")); !dup || q.Len() != 1 {
		t.Fatalf("dup=%v len=%d", dup, q.Len())
	}
}

// Decision 3: the brake discards everything unsent whatever the episode state.
func TestDiscardQueueWorksOutsideAnEpisode(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	running(t, q)
	q.Accept(member("b"))
	out := q.Interrupt(InterruptOpts{DiscardQueue: true}, true)
	if out.Result.Stop != StopDiscard || out.Head != HeadStopNow || out.Result.Discard == nil ||
		out.Result.Discard.Reason != DiscardQueue {
		t.Fatalf("discard = %+v", out)
	}
	sameIDs(t, "discarded", out.Result.Discard.Items, "b")

	// Nothing queued: still a stop, and no empty discard is kept.
	q2 := newQ(t, LedgerAtAccept)
	if out := q2.Interrupt(InterruptOpts{DiscardQueue: true}, false); out.Result.Discard != nil || q2.Discards() != nil {
		t.Fatalf("empty discard kept: %+v", out)
	}
}

// Decision 3: taken is not sent. A discard that takes the lock before the commit cancels the
// entry; one that comes after it leaves the stop to the hand-over, delivered exactly once.
func TestTakenEntryCancellableUntilCommit(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	h := q.Take()
	out := q.Interrupt(InterruptOpts{DiscardQueue: true}, true)
	if out.Head != HeadCancelled {
		t.Fatalf("head = %v, want cancelled", out.Head)
	}
	sameIDs(t, "discarded", out.Result.Discard.Items, "a")
	if q.Commit(h) {
		t.Fatal("a cancelled entry committed: it would start after the brake")
	}
	if q.Head() != nil {
		t.Fatal("the cancelled head is still taken")
	}
}

func TestCommittedEntryStopHandOver(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	q.Accept(member("b"))
	h := q.Take()
	q.Commit(h)
	out := q.Interrupt(InterruptOpts{DiscardQueue: true}, true)
	if out.Head != HeadStopPending {
		t.Fatalf("head = %v, want stop-pending", out.Head)
	}
	sameIDs(t, "discarded (committed is not)", out.Result.Discard.Items, "b")
	if !q.Received(h) {
		t.Fatal("the pump was not told to deliver the pending stop")
	}
	if q.Received(h) {
		t.Fatal("the pending stop was handed over twice")
	}
	// Received first, stop after: the stopping side delivers, at once.
	q2 := newQ(t, LedgerAtAccept)
	q2.Accept(member("a"))
	running(t, q2)
	if out := q2.Interrupt(InterruptOpts{}, true); out.Head != HeadStopNow {
		t.Fatalf("head = %v, want stop-now", out.Head)
	}
}

// A first stop on the lone input whose start is in flight stops it (it is the turn being
// stopped). It never reached the runtime, so its text is kept as a first_stop discard: without
// that it would be in neither the transcript nor the queue.
func TestFirstStopOnLoneStartingInput(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	h := q.Take()
	out := q.Interrupt(InterruptOpts{}, true)
	if out.Head != HeadCancelled || q.Episode() {
		t.Fatalf("out = %+v episode=%v", out, q.Episode())
	}
	if d := out.Result.Discard; d == nil || d.Reason != DiscardFirstStop {
		t.Fatalf("the stopped input was not kept for return: %+v", d)
	}
	sameIDs(t, "kept", q.Discards()[0].Items, "a")
	if q.Commit(h) {
		t.Fatal("the stopped start still committed")
	}
	q3 := newQ(t, LedgerAtAccept)
	q3.Accept(member("a"))
	h3 := q3.Take()
	q3.Commit(h3)
	if out := q3.Interrupt(InterruptOpts{}, true); out.Head != HeadStopPending {
		t.Fatalf("committed lone start: head = %v, want stop-pending", out.Head)
	}
	if !q3.Received(h3) {
		t.Fatal("stop not handed over")
	}
}

// Decision 1: input the pump holds behind another client's turn (opencode) or that the runtime
// holds behind a turn this driver did not start (muse) is queued: a first stop lets it
// continue, a second stop cancels or stops it.
func TestHeldEntryIsQueued(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	h := q.Take()
	q.Hold(h, true)
	out := q.Interrupt(InterruptOpts{}, true)
	if out.Head != HeadKept || !q.Episode() {
		t.Fatalf("first stop on a held entry: %+v episode=%v", out, q.Episode())
	}
	sameIDs(t, "shown", q.Items(), "a")
	out = q.Interrupt(InterruptOpts{}, true)
	if out.Result.Stop != StopSecond || out.Head != HeadCancelled {
		t.Fatalf("second stop on a held entry: %+v", out)
	}
	sameIDs(t, "discarded", out.Result.Discard.Items, "a")

	// Sent to the runtime behind another turn: shown as sent, stopped when it starts.
	q2 := newQ(t, LedgerAtAccept)
	q2.Accept(member("a"))
	h2 := q2.Take()
	q2.Commit(h2)
	q2.Hold(h2, true)
	if it := q2.Items(); len(it) != 1 || it[0].State != EntrySent {
		t.Fatalf("items = %+v", it)
	}
	if out := q2.Interrupt(InterruptOpts{}, true); out.Head != HeadKept {
		t.Fatalf("first stop: %v", out.Head)
	}
	if out := q2.Interrupt(InterruptOpts{}, true); out.Head != HeadStopPending || out.Result.Discard != nil {
		t.Fatalf("second stop: %+v", out)
	}
	if !q2.Received(h2) {
		t.Fatal("stop not handed over when the held turn started")
	}
}

// Decision 5: removal by id draws the same line as a discard.
func TestRemove(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	q.Accept(member("b"))
	q.Accept(TurnInput{Prompt: "c", ClientMessageID: "c", Attachments: []string{"/x.png"}, Origin: Origin{Kind: OriginMember}})
	h := q.Take()

	it, err := q.Remove("c")
	if err != nil || it.Text != "c" || len(it.Attachments) != 1 || it.State != "" {
		t.Fatalf("remove queued = %+v, %v", it, err)
	}
	if _, err := q.Remove("a"); err != nil {
		t.Fatalf("remove taken-but-uncommitted: %v", err)
	}
	if q.Commit(h) {
		t.Fatal("a removed entry committed")
	}
	h = q.Take()
	q.Commit(h)
	if _, err := q.Remove("b"); !errors.Is(err, ErrAlreadyStarted) {
		t.Fatalf("remove committed = %v, want already started", err)
	}
	if _, err := q.Remove("zzz"); !errors.Is(err, ErrNotQueued) {
		t.Fatalf("remove unknown = %v, want not queued", err)
	}
}

// Removing the last queued entry ends the episode once nothing is taken.
func TestRemoveEndsTheEpisodeWhenNothingIsLeft(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	a := running(t, q)
	q.Accept(peer("b"))
	q.Interrupt(InterruptOpts{}, true)
	q.Settle(a)
	if _, err := q.Remove("b"); err != nil {
		t.Fatal(err)
	}
	if q.Episode() {
		t.Fatal("episode open with nothing queued or running")
	}
}

// Decision 4: discards are kept per discard, the last five, and a dismissal drops one.
func TestDiscardsKeptPerDiscardCappedAndDismissed(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	var first string
	for i := 0; i < maxDiscards+1; i++ {
		q.Accept(member(fmt.Sprint("m", i)))
		d := q.Interrupt(InterruptOpts{DiscardQueue: true}, true).Result.Discard
		if i == 0 {
			first = d.ID
		}
	}
	ds := q.Discards()
	if len(ds) != maxDiscards || ds[0].Items[0].ID != "m1" || ds[len(ds)-1].Items[0].ID != "m5" {
		t.Fatalf("kept = %+v", ds)
	}
	if q.DismissDiscard(first) {
		t.Fatal("the oldest discard should have been pushed out")
	}
	if !q.DismissDiscard(ds[2].ID) || q.DismissDiscard(ds[2].ID) || len(q.Discards()) != maxDiscards-1 {
		t.Fatal("dismiss did not drop exactly that discard")
	}
	if len(q.Discards()) > 0 && q.Discards()[0].ID != ds[0].ID {
		t.Fatal("dismiss disturbed the order")
	}
}

// Requeue returns an entry the runtime never received — unless a stop was aimed at it.
func TestRequeue(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	q.Accept(member("b"))
	h := q.Take()
	q.Commit(h)
	if !q.Requeue(h) {
		t.Fatal("requeue refused")
	}
	sameIDs(t, "after requeue", q.Items(), "a", "b")

	h = q.Take()
	q.Commit(h)
	q.Interrupt(InterruptOpts{}, true) // first stop: the committed start is the turn being stopped
	if q.Requeue(h) {
		t.Fatal("an entry with a stop pending was put back and would start later")
	}
	sameIDs(t, "after a stopped requeue", q.Items(), "b")
}

// Decision 8: teardown discards everything and keeps nothing for return.
func TestDropAllKeepsNothing(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	running(t, q)
	q.Accept(member("b"))
	q.Interrupt(InterruptOpts{}, true)
	q.DropAll()
	if q.Len() != 0 || q.Episode() || q.Discards() != nil {
		t.Fatalf("after DropAll: len=%d episode=%v discards=%v", q.Len(), q.Episode(), q.Discards())
	}
}

func TestItemsStates(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	q.Accept(member("b"))
	h := q.Take()
	if it := q.Items(); it[0].State != EntryQueued || it[1].State != EntryQueued {
		t.Fatalf("taken = %+v", it)
	}
	q.Commit(h)
	if it := q.Items(); it[0].State != EntryCommitted {
		t.Fatalf("committed = %+v", it)
	}
	q.Received(h)
	sameIDs(t, "received is a turn, not queued", q.Items(), "b")
	if fmt.Sprint(q.Texts()) != "[member b]" {
		t.Fatalf("texts = %v", q.Texts())
	}
}

// A stale token (an earlier generation's pump) cannot commit or settle the entry that replaced it.
func TestStaleTokenIsIgnored(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	q.Accept(member("b"))
	a := q.Take()
	q.Remove("a")
	b := q.Take()
	if q.Commit(a) {
		t.Fatal("stale commit")
	}
	q.Settle(a)
	if q.Head() != b {
		t.Fatal("stale settle released the live entry")
	}
}

// Decision 1: input accepted while nothing runs is starting, even before the pump has taken it.
// A first stop in that window stops it; it must not survive as "queued" and start afterwards.
func TestFirstStopBeforeThePumpTakesTheLoneInput(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	q.Accept(member("b"))
	out := q.Interrupt(InterruptOpts{}, false)
	if out.Head != HeadCancelled || out.Result.Discard == nil || out.Result.Discard.Reason != DiscardFirstStop {
		t.Fatalf("out = %+v", out)
	}
	sameIDs(t, "kept", out.Result.Discard.Items, "a")
	sameIDs(t, "left", q.Items(), "b")
	if !q.Episode() {
		t.Fatal("b is still queued: the episode must be open")
	}
	// Behind a running turn the same queue is queued input: the first stop leaves it.
	q2 := newQ(t, LedgerAtAccept)
	q2.Accept(member("a"))
	if out := q2.Interrupt(InterruptOpts{}, true); out.Head != HeadNone || q2.Len() != 1 {
		t.Fatalf("busy: out = %+v len = %d", out, q2.Len())
	}
}

// LedgerAtTake records at Take; an entry Requeue puts back must not then be read as a resend.
func TestLedgerAtTakeRequeueIsNotAResend(t *testing.T) {
	q := newQ(t, LedgerAtTake)
	q.Accept(member("a"))
	h := q.Take()
	q.Commit(h)
	q.Requeue(h)
	h = q.Take()
	if h == nil || h.ID() != "a" {
		t.Fatal("the requeued entry was dropped as a resend")
	}
	q.Settle(h)
	q.Accept(member("a"))
	if h := q.Take(); h != nil {
		t.Fatal("a real resend after the requeue was taken")
	}
}

// AcceptOutside (codex's native steer) does the resend check itself: a resend neither delivers
// nor ends the episode.
func TestAcceptOutsideResend(t *testing.T) {
	for _, at := range []LedgerPoint{LedgerAtAccept, LedgerAtTake} {
		q := newQ(t, at)
		q.Accept(member("a"))
		running(t, q)
		q.Accept(member("b"))
		q.Interrupt(InterruptOpts{}, true)
		if _, dup := q.AcceptOutside(member("b")); !dup {
			t.Fatalf("%v: a resend of a queued id was not a dup", at)
		}
		if _, dup := q.AcceptOutside(member("a")); at == LedgerAtTake && !dup {
			t.Fatalf("%v: a resend of a taken id was not a dup", at)
		}
		if !q.Episode() {
			t.Fatalf("%v: a resend ended the episode", at)
		}
		if _, dup := q.AcceptOutside(member("s")); dup || q.Episode() {
			t.Fatalf("%v: new steer dup=%v episode=%v", at, dup, q.Episode())
		}
		if _, dup := q.AcceptOutside(member("s")); !dup {
			t.Fatalf("%v: the same steer twice was not a dup", at)
		}
	}
}

// A resend of an id already queued is not queued twice: a discard would carry it twice and the
// Console would restore the same text twice.
func TestResendIsQueuedOnce(t *testing.T) {
	for _, at := range []LedgerPoint{LedgerAtAccept, LedgerAtTake} {
		q := newQ(t, at)
		q.Accept(member("a"))
		running(t, q)
		q.Accept(member("b"))
		q.Accept(member("b"))
		d := q.Interrupt(InterruptOpts{DiscardQueue: true}, true).Result.Discard
		sameIDs(t, fmt.Sprint(at, " discarded"), d.Items, "b")
	}
}

// muse: turn/start is sent while another client's turn runs, and a first stop lands before the
// "queued" answer. The stop was pending on the head as the turn being started; once Hold says it
// waits behind that other turn, the stop is redirected to it and the head continues.
func TestHoldRedirectsAFirstStopPendingOnTheHead(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	h := q.Take()
	q.Commit(h)
	if out := q.Interrupt(InterruptOpts{}, false); out.Head != HeadStopPending {
		t.Fatalf("head = %v", out.Head)
	}
	if !q.Hold(h, true) {
		t.Fatal("the first stop was not redirected to the turn the head waits behind")
	}
	if q.Received(h) {
		t.Fatal("the redirected stop still reached the held input when it started")
	}
	if !q.Episode() {
		t.Fatal("the held input still runs: the episode must be open")
	}

	// From a second stop (or a discard) the pending stop stays on the head.
	for _, second := range []InterruptOpts{{DiscardQueue: true}, {}} {
		q2 := newQ(t, LedgerAtAccept)
		q2.Accept(member("a"))
		h2 := q2.Take()
		q2.Commit(h2)
		q2.Accept(member("b")) // queued behind: a first stop opens an episode
		q2.Interrupt(InterruptOpts{}, false)
		if out := q2.Interrupt(second, false); out.Result.Stop == StopFirst {
			t.Fatalf("%+v: not a discarding stop", second)
		}
		if q2.Hold(h2, true) {
			t.Fatalf("%+v: a discarding stop was redirected away from the head", second)
		}
		if !q2.Received(h2) {
			t.Fatalf("%+v: the discarding stop did not reach the head when it started", second)
		}
	}
}

// A committed start stopped by a first stop is not kept: it has reached the runtime, and the
// transcript is where it shows.
func TestFirstStopOnCommittedStartKeepsNothing(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(member("a"))
	h := q.Take()
	q.Commit(h)
	if out := q.Interrupt(InterruptOpts{}, false); out.Result.Discard != nil {
		t.Fatalf("committed input kept as a discard: %+v", out.Result.Discard)
	}
	// Held behind another turn: a first stop keeps it running, nothing is discarded.
	q2 := newQ(t, LedgerAtAccept)
	q2.Accept(member("a"))
	h2 := q2.Take()
	q2.Hold(h2, true)
	if out := q2.Interrupt(InterruptOpts{}, true); out.Result.Discard != nil || out.Head != HeadKept {
		t.Fatalf("held input: %+v", out)
	}
}

// On LedgerAtTake a discarded or removed id was never recorded by Take; it is recorded when it
// goes, so a retry under the same id is dropped like on LedgerAtAccept.
func TestLedgerAtTakeRecordsDiscardedAndRemovedIDs(t *testing.T) {
	q := newQ(t, LedgerAtTake)
	q.Accept(member("a"))
	running(t, q)
	q.Accept(member("b"))
	q.Accept(member("c"))
	if _, err := q.Remove("c"); err != nil {
		t.Fatal(err)
	}
	q.Interrupt(InterruptOpts{DiscardQueue: true}, true)
	for _, id := range []string{"b", "c"} {
		if _, dup := q.Accept(member(id)); !dup {
			t.Errorf("a retry of %s after it was discarded or removed was queued again", id)
		}
	}
}

// A queued input the gate refuses stays queued, in order, and is taken once the gate allows it.
func TestQueuedTurnGateHoldsInput(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	allow := false
	asked := ""
	QueuedTurnGate = func(session string) bool { asked = session; return allow }
	t.Cleanup(func() { QueuedTurnGate = nil })
	q.Accept(member("a"))
	q.Accept(member("b"))
	if got := q.Take(); got != nil || asked != "tq" {
		t.Fatalf("taken past a refusing gate: %+v (asked %q)", got, asked)
	}
	sameIDs(t, "queue held by the gate", q.Items(), "a", "b")
	allow = true
	if got := q.Take(); got == nil || got.In.ClientMessageID != "a" {
		t.Fatalf("after the gate allows: %+v", got)
	}
}
