package codex

import (
	"context"
	"errors"
	"log"
	"os"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/turnchange"
)

// The rollout names the files of an apply_patch and nothing about what a shell command wrote, so
// a Managed turn's working copy is compared across the turn (internal/turnchange). Nothing reads
// the records yet, and recording is off unless this is "1": it costs git runs at both ends of
// every turn.
const turnChangesEnv = "AF_CODEX_TURN_CHANGES"

func turnChangesOn() bool { return os.Getenv(turnChangesEnv) == "1" }

// beginTurnChanges reads the working copy a turn is about to start in. No comparison is worth
// failing a turn for: an error is logged and the turn goes on without one.
func (h *threadHandle) beginTurnChanges() *turnchange.Start {
	if !turnChangesOn() {
		return nil
	}
	start, err := turnchange.Begin(context.Background(), h.slotSid, h.dir)
	if err != nil && !errors.Is(err, turnchange.ErrNoRepository) { // a space or a plain folder
		log.Printf("codex managed: turn changes of %s not recorded: %v", h.name, err)
	}
	return start
}

func bindTurnChanges(start *turnchange.Start, thread, turn string) {
	if err := start.Bind(thread, turn); err != nil {
		log.Printf("codex managed: turn changes of turn %s not recorded: %v", turn, err)
	}
}

// finishTurnChanges records the turn's changes once it is known to have ended. TurnUnknown is a
// lost connection: the turn may still be running, and its completion arrives on the next one.
func (h *threadHandle) finishTurnChanges(thread, turn string, st agents.TurnState) {
	if !turnChangesOn() || st == agents.TurnUnknown {
		return
	}
	if err := turnchange.Finish(context.Background(), h.slotSid, thread, turn); err != nil {
		log.Printf("codex managed: turn changes of %s not recorded: %v", h.name, err)
	}
}

var _ agents.SlotPurger = agentImpl{}

// PurgeSlot drops the recorded turn changes with the session, whatever the switch says now.
func (agentImpl) PurgeSlot(m session.Meta, _ []session.Meta) {
	if err := turnchange.Remove(session.UUID(m.Dir, m.Name)); err != nil {
		log.Printf("codex: remove the turn changes of %s: %v", m.Name, err)
	}
}
