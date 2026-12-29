package sessionx

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// CodexQuestionNotice is the notification for the question id that m waits on, and the key that
// tells it once: the notification poll and the end of the turn both find the same question.
// codex has no hook for a question, so neither event comes from one.
func CodexQuestionNotice(m session.Meta, id string) (key string, ev notice.Event) {
	ev = notice.New("question", m.Name, m.Kind, session.Display(m))
	// P2b managed (docs/log/37): the pending question's payload lets an interact-capable provider
	// render option buttons. Read from the live driver handle (no resume); without one the notice
	// still goes out, button-less (Console fallback).
	if q, ok := codex.PendingInteraction(m.Name); ok {
		ev.Payload["questions"] = q
	}
	return "codex-question:" + m.Name + ":" + id, ev
}

// notifyTurnEndOnQuestion tells the end of a turn that leaves a question open as that question, so
// the member is not told twice that the session waits for them. ended is the turn's answer-ready
// event and endKey the key it is told once under. false: no question is open, and nothing was told.
//
// The chat bridge gets an event of its own, because ended's text must reach it even when the
// question was told before the turn ended.
//
// On the Terminal route this runs in the Stop hook's process, whose rollout probe starts at the
// file's tail (openQuestions): a question further back is not found, and both events go out.
func notifyTurnEndOnQuestion(m session.Meta, endKey string, ended notice.Event) bool {
	if m.Kind != session.KindCodex {
		return false
	}
	id := codex.AsyncQuestionID(m)
	if id == "" {
		return false
	}
	key, q := CodexQuestionNotice(m, id)
	center := q
	center.NoBridge = true
	first, err := notice.PutFirst(key, center)
	if err != nil {
		return false
	}
	chat := ended
	if first {
		chat = q
		if body, ok := ended.Payload["body"]; ok {
			chat.Payload["body"] = body
		}
	}
	chat.BridgeOnly, chat.OnQuestion = true, true
	_ = notice.PutOnce(endKey, chat)
	return true
}
