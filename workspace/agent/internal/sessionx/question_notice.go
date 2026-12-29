package sessionx

import (
	"encoding/json"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// CodexQuestionNotice is the notification for the question id that m waits on, and the key that
// tells it once: the notification poll and the end of the turn both find the same question.
// codex has no hook for a question, so neither event comes from one. questions, when known, lets
// an interact-capable chat provider render option buttons; without them the notice still goes out.
func CodexQuestionNotice(m session.Meta, id string, questions json.RawMessage) (key string, ev notice.Event) {
	ev = notice.New("question", m.Name, m.Kind, session.Display(m))
	if questions != nil {
		ev.Payload["questions"] = questions
	}
	return "codex-question:" + m.Name + ":" + id, ev
}

// notifyTurnEndOnQuestion tells the end of a turn that leaves a question open as that question, so
// the member is not told twice that the session waits for them. ended is the turn's answer-ready
// event and endKey the key it is told once under. false: no question is open, or nothing was told.
func notifyTurnEndOnQuestion(m session.Meta, endKey string, ended notice.Event) bool {
	if m.Kind != session.KindCodex {
		return false
	}
	id, questions := codex.QuestionLeftByTurn(m)
	if id == "" {
		return false
	}
	key, q := CodexQuestionNotice(m, id, questions)
	if body, ok := ended.Payload["body"]; ok {
		q.Payload["body"] = body
	}
	return notice.PutTurnEnd(endKey, key, q, ended) == nil
}
