package agents

import (
	"errors"
	"io/fs"
	"os"
	"testing"
)

func TestReserveSteerDropsStaleEntry(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(peer("gone"))
	q.Accept(peer("waiting"))
	if err := os.Remove(heldFile(q.name, "gone")); err != nil {
		t.Fatal(err)
	}

	if _, err := q.ReserveSteer("gone", func(TurnInput) bool { return true }); !errors.Is(err, ErrNotQueued) {
		t.Fatalf("reserve stale report = %v, want %v", err, ErrNotQueued)
	}
	sameIDs(t, "remaining queue", q.Items(), "waiting")
	if q.Steering() {
		t.Fatal("a stale report reserved the queue")
	}
}

func TestFinishSteerHidesAcknowledgedReportWhenDeletionFails(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(peer("selected"))
	q.Accept(peer("waiting"))
	if _, err := q.ReserveSteer("selected", func(TurnInput) bool { return true }); err != nil {
		t.Fatal(err)
	}
	parked := heldFile(q.name, "selected") + unconfirmedSteerExt
	err := q.finishSteer("selected", true, false, func(path string) error {
		if path != parked {
			t.Fatalf("removed %q, want parked report %q", path, parked)
		}
		return &os.PathError{Op: "remove", Path: path, Err: fs.ErrPermission}
	})
	if err != nil {
		t.Fatalf("retire acknowledged report = %v", err)
	}
	sameIDs(t, "live queue", q.Items(), "waiting")
	sameIDs(t, "live unconfirmed", q.ParkedSteers())
	fresh := NewTurnQueue(q.name, nil, LedgerAtAccept)
	fresh.adoptHeld()
	sameIDs(t, "queue after restart", fresh.Items(), "waiting")
	sameIDs(t, "unconfirmed after restart", fresh.ParkedSteers())
}

func TestRequeuedDeclineDoesNotMarkNextSteer(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	in := peer("selected")
	in.Attachments = []string{"report.txt"}
	q.Accept(in)
	eligible := func(TurnInput) bool { return true }
	if _, err := q.ReserveSteer("selected", eligible); err != nil {
		t.Fatal(err)
	}
	path := heldFile(q.name, "selected")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := q.FinishSteer("selected", false, true); !errors.Is(err, ErrQueuedReportDeclined) {
		t.Fatalf("refusal with a blocked restore = %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := q.RequeueDeclinedSteer("selected"); err != nil {
		t.Fatal(err)
	}
	restored, err := q.ReserveSteer("selected", eligible)
	if err != nil || len(restored.Attachments) != 1 || restored.Attachments[0] != "report.txt" {
		t.Fatalf("reserve recovered report = %+v, %v", restored, err)
	}
	fresh := NewTurnQueue(q.name, nil, LedgerAtAccept)
	if got := fresh.ParkedSteers(); len(got) != 1 || got[0].State != EntryUnconfirmed {
		t.Fatalf("restart during the next attempt = %+v", got)
	}
}

func TestDeclineIsRecoverableInLiveQueueWhenTokenCannotBeWritten(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(peer("selected"))
	if _, err := q.ReserveSteer("selected", func(TurnInput) bool { return true }); err != nil {
		t.Fatal(err)
	}
	path := heldFile(q.name, "selected")
	parked := path + unconfirmedSteerExt
	if err := os.Chmod(parked, 0o400); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(parked, os.O_WRONLY, 0)
	if err == nil {
		f.Close()
		t.Skip("the file mode is not enforced for this user")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := q.FinishSteer("selected", false, true); !errors.Is(err, ErrQueuedReportDeclined) {
		t.Fatalf("finish declined steer = %v", err)
	}
	sameIDs(t, "live queue", q.Items())
	if got := q.ParkedSteers(); len(got) != 1 || got[0].State != EntryDeclined {
		t.Fatalf("live parked reports = %+v, want decline", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	fresh := NewTurnQueue(q.name, nil, LedgerAtAccept)
	fresh.adoptHeld()
	sameIDs(t, "queue after restart", fresh.Items())
	if got := fresh.ParkedSteers(); len(got) != 1 || got[0].State != EntryUnconfirmed {
		t.Fatalf("parked reports after restart = %+v, want unconfirmed", got)
	}
	if err := fresh.RequeueDeclinedSteer("selected"); !errors.Is(err, ErrNotQueued) {
		t.Fatalf("requeue unconfirmed report = %v", err)
	}
	if err := q.RequeueDeclinedSteer("selected"); err != nil {
		t.Fatal(err)
	}
	sameIDs(t, "recovered live queue", q.Items(), "selected")
}
