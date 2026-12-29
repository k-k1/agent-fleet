package opencode

import (
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// A delivery's first turn (ADR 0137 §7) is recognised by the id its prompt was sent under. The
// create writes "working" itself right after Send returns, which can land on either side of the
// driver's own start, so both orders must settle.
func TestDeliveryFirstTurnIsSettledByItsOwnTurn(t *testing.T) {
	for _, tc := range []struct {
		name, id   string
		writeFirst bool
	}{
		{"thread, driver starts first", "t_thread1", false},
		{"thread, create writes first", "t_thread1", true},
		{"queue, driver starts first", "q_delivery1", false},
		{"queue, create writes first", "q_delivery1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, srv := newMockServe(t)
			m.turnDelay = time.Minute // the turn ends when the test says so
			h := newTestHandle(t, srv)
			t.Cleanup(func() { endTurn(m) }) // a failing case must not leave the pump in its turn
			h.ocSid = "sid-first-turn"       // the subtest's name has a slash, and the sid is a file name

			status.ArmFirstTurn(h.ocSid, false)
			status.MarkFirstTurnDelivering(h.ocSid, tc.id)

			// Holding the pump in its busy check keeps the driver's start behind the create's write.
			gate := make(chan struct{})
			release := sync.OnceFunc(func() {
				m.mu.Lock()
				m.statusGate = nil
				m.mu.Unlock()
				close(gate)
			})
			t.Cleanup(release) // runs before the pump wait, which a parked status call would hang
			if tc.writeFirst {
				m.mu.Lock()
				m.statusGate = gate
				m.mu.Unlock()
			}
			if err := h.Send(agents.TurnInput{Prompt: "go", ClientMessageID: tc.id,
				Origin: agents.Origin{Kind: agents.OriginQueue}}); err != nil {
				t.Fatal(err)
			}
			if !tc.writeFirst {
				waitTurns(t, m, 1)
			}
			status.PersistRev(h.ocSid, "working")
			if tc.writeFirst {
				release()
				waitTurns(t, m, 1)
			}

			if !status.FirstTurnRunning(h.ocSid) || status.FirstTurnOver(h.ocSid) {
				t.Fatal("the delivery's turn is running, but its ledger does not say so")
			}
			endTurn(m)
			waitState(t, h, agents.TurnCompleted)
			waitPumpIdle(t, h)
			got, ok := status.ReadFirstTurn(h.ocSid)
			if !ok || got.Outcome != status.TurnOutcomeClean {
				t.Fatalf("first turn = %+v, %v; want settled clean", got, ok)
			}
		})
	}
}

// The persisted ledger outlives an Agent update: an input recorded as "msg_af_"+id is not run a
// second time when it is sent again under id.
func TestResendOfAPrefixedLedgerEntryIsNotRun(t *testing.T) {
	m, srv := newMockServe(t)
	h := newTestHandle(t, srv)
	ledger.SeenOrRecord(h.name, "msg_af_q_delivery1")

	if err := h.Send(memberInput("again", "q_delivery1")); err != nil {
		t.Fatal(err)
	}
	waitPumpIdle(t, h)
	if got := sentTurns(m); len(got) != 0 {
		t.Fatalf("turns sent = %q, want none for a resend", got)
	}

	if err := h.Send(memberInput("new", "q_delivery2")); err != nil {
		t.Fatal(err)
	}
	waitState(t, h, agents.TurnCompleted)
	waitPumpIdle(t, h)
	if got := sentTurns(m); len(got) != 1 || got[0] != "new" {
		t.Fatalf("turns sent = %q, want the new input", got)
	}
}
