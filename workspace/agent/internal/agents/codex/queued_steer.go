package codex

import (
	"errors"
	"log"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func isAnswerEnvelope(prompt, from string) bool {
	prefix := "[agent-fleet:peer from=" + from + " intent=answer reply=none"
	rest, ok := strings.CutPrefix(prompt, prefix)
	return ok && (strings.HasPrefix(rest, "] ") || strings.HasPrefix(rest, " queued="))
}

func (h *threadHandle) childReport(origin agents.Origin, prompt string) bool {
	if origin.Kind != agents.OriginPeer ||
		!isAnswerEnvelope(prompt, origin.From) {
		return false
	}
	child, ok := session.ReadMeta(origin.From)
	return ok && session.OriginOf(child) == session.OriginSession && child.OriginSession == h.name
}

// steerableTurn is read under h.mu by both the queue view and the action.
func (h *threadHandle) steerableTurn() string {
	if !h.alive || !h.running || h.pending() != nil || h.client == nil || h.tq().Steering() {
		return ""
	}
	switch h.state {
	case agents.TurnRunning, agents.TurnQueued:
		return h.turnID
	default:
		return ""
	}
}

var errSteerHeldBack = errors.New("the project was paused before the report was sent")

// SteerQueuedReport never falls back to Steer or Send: only the selected turn can
// accept it. A refusal either restores ordinary queue delivery or leaves the report parked.
func (h *threadHandle) SteerQueuedReport(id, turnID string) (bool, error) {
	h.mu.Lock()
	if h.pending() != nil {
		h.mu.Unlock()
		return false, agents.ErrQuestionPending
	}
	if turnID == "" || h.steerableTurn() != turnID ||
		(agents.QueuedTurnGate != nil && !agents.QueuedTurnGate(h.name)) {
		h.mu.Unlock()
		return false, agents.ErrQueuedSteerUnavailable
	}
	q := h.tq()
	in, err := q.ReserveSteer(id, func(in agents.TurnInput) bool {
		return h.childReport(in.Origin, in.Prompt)
	})
	cl, tid := h.client, h.tid
	h.mu.Unlock()
	if err != nil {
		return false, err
	}

	err = h.afterProject(cl, func(admit func() bool) error {
		epoch := agents.HoldEpoch.Load()
		h.mu.Lock()
		held := h.tq().HeldBackNow(in) // the wait for the project's block can be long
		h.mu.Unlock()
		if held {
			return errSteerHeldBack
		}
		return steerTurn(cl, tid, turnID, in, func() bool { // refused, afterProject comes back here
			return agents.HoldEpoch.Load() == epoch && (admit == nil || admit())
		})
	})
	var rejection *rpcError
	refused := errors.As(err, &rejection) || errors.Is(err, errWriterClosed) || errors.Is(err, errSteerHeldBack)
	h.mu.Lock()
	finishErr := q.FinishSteer(id, err == nil, refused)
	h.mu.Unlock()
	// turn/completed may already have tried to run the pump while the entry
	// was reserved. Nudge it only after the queue is settled.
	h.resumePump()
	if finishErr != nil {
		log.Printf("codex managed: settle queued steer in %s: %v", h.name, finishErr)
	}
	switch {
	case err == nil && finishErr == nil:
		return true, nil
	case refused && finishErr == nil:
		return false, nil
	case errors.Is(finishErr, agents.ErrQueuedReportDeclined):
		return false, agents.ErrQueuedReportDeclined
	default:
		return false, agents.ErrDeliveryUnconfirmed
	}
}

func (h *threadHandle) RequeueDeclinedReport(id string) error {
	h.mu.Lock()
	err := h.tq().RequeueDeclinedSteer(id)
	h.mu.Unlock()
	if err == nil {
		h.resumePump()
	}
	return err
}

func steerTurn(cl *appClient, threadID, turnID string, in agents.TurnInput, admit func() bool) error {
	_, err := cl.callIf("turn/steer", map[string]any{
		"threadId":            threadID,
		"expectedTurnId":      turnID,
		"input":               buildInput(in),
		"clientUserMessageId": in.ClientMessageID,
	}, 15*time.Second, admit)
	return err
}
