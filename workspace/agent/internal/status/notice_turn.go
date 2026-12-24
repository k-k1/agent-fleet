package status

import (
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// The turn a watch's notice starts, kept by the rules of a delivery's first turn (first_turn.go): what
// a member allowed for that turn (ADR 0155 decision 4) must not reach any other. It has a store of its
// own, because the first turn's ledger is kept for the Control Plane as long as the session.
var noticeTurns = fstore.JSON[FirstTurn](paths.AgentStateDir, "session-notice-turn", ".json")

// turnLedgers are written from the same turn starts and ends. A kind whose turn end is only polled, or
// whose driver marks its turns, is never armed for a notice.
var turnLedgers = []fstore.Store[FirstTurn]{firstTurns, noticeTurns}

// ArmNoticeTurn is called right before a notice is typed into sid: the next turn is the notice's.
func ArmNoticeTurn(sid string) error {
	unlock, _ := lockSid(sid)
	defer unlock()
	return noticeTurns.Write(sid, FirstTurn{ArmedAt: time.Now().Format(time.RFC3339Nano), Delivering: true})
}

// NoticeTurnRunning reports whether sid is in the turn that ArmNoticeTurn announced.
func NoticeTurnRunning(sid string) bool {
	t, ok := noticeTurns.Read(sid)
	return ok && t.Starts == 1 && !t.Done && !t.Void
}
