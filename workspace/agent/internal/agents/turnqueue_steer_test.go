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

func TestRetireSteerHidesAcknowledgedReportWhenDeletionFails(t *testing.T) {
	q := newQ(t, LedgerAtAccept)
	q.Accept(peer("selected"))
	q.Accept(peer("waiting"))
	if _, err := q.ReserveSteer("selected", func(TurnInput) bool { return true }); err != nil {
		t.Fatal(err)
	}
	parked := heldFile(q.name, "selected") + unconfirmedSteerExt
	err := retireSteer(parked, func(path string) error {
		if path != parked {
			t.Fatalf("removed %q, want parked report %q", path, parked)
		}
		return &os.PathError{Op: "remove", Path: path, Err: fs.ErrPermission}
	})
	if err != nil {
		t.Fatalf("retire acknowledged report = %v", err)
	}
	fresh := NewTurnQueue(q.name, nil, LedgerAtAccept)
	fresh.adoptHeld()
	sameIDs(t, "queue after restart", fresh.Items(), "waiting")
	sameIDs(t, "unconfirmed after restart", fresh.UnconfirmedSteers())
}
