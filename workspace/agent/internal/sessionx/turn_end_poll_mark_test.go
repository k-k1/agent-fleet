package sessionx

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// pollMarkAgent is cursor with a source that counts which of the two marks is read.
type pollMarkAgent struct {
	agents.Agent
	turn, poll *int
}

func (a pollMarkAgent) LiveStateTraits() agents.LiveStateTraits {
	return agents.LiveStateTraits{PolledTurnEnd: true,
		TurnMark: func(session.Meta) (string, bool) { *a.turn++; return "m", true },
		PollMark: func(session.Meta) (string, bool) { *a.poll++; return "m", true }}
}

// The sessions list reads a kind's PollMark, both ahead of the state and behind it: TurnMark may
// wait, which would hold every row behind this one.
func TestPolledReadTakesThePollMark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var turn, poll int
	a := pollMarkAgent{AgentOf(session.KindCursor), &turn, &poll}
	t.Cleanup(agentreg.SwapForTest(session.KindCursor, a))
	m := session.Meta{Name: "pollmark", Dir: t.TempDir(), Kind: session.KindCursor}
	sid := session.UUID(m.Dir, m.Name)
	status.RecordTurnEndSeen(sid, status.PersistInput(sid), status.TurnEndSeen{Exact: true})

	read := beginPolledRead(m)
	if got := read.turnEndReadAt("idle", status.LatestTurnEndExact(sid)); got == "" {
		t.Fatal("control: the end is not told as read")
	}
	if turn != 0 || poll != 2 {
		t.Errorf("TurnMark read %d times and PollMark %d, want 0 and 2", turn, poll)
	}
}
