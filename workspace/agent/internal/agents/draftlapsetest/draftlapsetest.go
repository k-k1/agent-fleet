// Package draftlapsetest fakes, for the drivers' tests, a draft that lapses in the window between a
// queued input's judgement and its write.
package draftlapsetest

import (
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// Input is a drafted member input under id whose record changes, and lapses, while it is judged the
// second time: at Take it holds, and at Commit the answer is already out of date. refused says that
// the queue then reported it as never sent.
func Input(t *testing.T, id string) (in agents.TurnInput, refused func() bool) {
	t.Helper()
	var asked atomic.Int32
	var unsent atomic.Bool
	wasHolds, wasNot := agents.DraftHolds, agents.OnInputNotTaken
	t.Cleanup(func() { agents.DraftHolds, agents.OnInputNotTaken = wasHolds, wasNot })
	agents.DraftHolds = func(string, string) bool {
		n := asked.Add(1)
		if n == 2 {
			sendgen.Write()()
		}
		return n <= 2
	}
	agents.OnInputNotTaken = func(_, got string, never bool) {
		if never && got == id {
			unsent.Store(true)
		}
	}
	return agents.TurnInput{Prompt: "drafted", ClientMessageID: id, OwnTurn: true,
		Origin: agents.Origin{Kind: agents.OriginMember}, Draft: &agents.DraftRef{Message: "m1", Key: "k1"}}, unsent.Load
}
