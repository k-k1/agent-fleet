package status

import "testing"

func TestANoticeTurnIsOnlyTheNextOne(t *testing.T) {
	const sid = "00000000-0000-5000-8000-0000000000aa"
	t.Setenv("HOME", t.TempDir())
	arm := func() {
		t.Helper()
		if err := ArmNoticeTurn(sid); err != nil {
			t.Fatal(err)
		}
	}
	working := func(prompt string) { PersistOpen(sid, "working", prompt) }
	idle := func(prompt string) { PersistTurnEndFor(sid, "idle", "", prompt) }
	want := func(when string, running bool) {
		t.Helper()
		if NoticeTurnRunning(sid) != running {
			t.Errorf("%s: running = %v", when, !running)
		}
	}
	ArmFirstTurn(sid, false)
	MarkFirstTurnDelivering(sid, "")
	working("p0")
	idle("p0")
	first, _ := ReadFirstTurn(sid)

	arm()
	want("before the turn", false)
	working("") // the send's own mark
	working("p1")
	want("in the turn", true)
	idle("p1")
	want("after it", false)
	working("p2")
	want("in a later turn", false)
	idle("p2")

	arm()
	working("p3")
	working("p4") // the end of p3 was never seen
	want("in a turn after an end that was missed", false)
	idle("p4")

	arm()
	working("p5")
	Remove(sid) // a stop
	want("after a stop", false)

	if now, ok := ReadFirstTurn(sid); !ok || now != first {
		t.Errorf("the first turn's record changed: %+v, was %+v", now, first)
	}
	RemoveFirstTurn(sid)
	if _, ok := noticeTurns.Read(sid); ok {
		t.Error("the notice's record outlives its session")
	}
}
