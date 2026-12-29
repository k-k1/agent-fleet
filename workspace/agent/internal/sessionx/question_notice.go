package sessionx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// CodexQuestionNotice is the notification for the question id that m waits on, and the key that
// tells it once: the notification poll and the end of the turn both find the same question.
// codex has no hook for a question, so neither event comes from one. questions, when known, lets
// an interact-capable chat provider render option buttons; without them the notice still goes out.
func CodexQuestionNotice(m session.Meta, id string, questions json.RawMessage) (key string, ev notice.Event) {
	key = "codex-question:" + m.Name + ":" + id
	ev = notice.New("question", m.Name, m.Kind, session.Display(m))
	// The same id each time: if the question is written again because its marker was not, the Control
	// Plane still takes it once.
	sum := sha256.Sum256([]byte(key))
	ev.ID = hex.EncodeToString(sum[:16])
	if questions != nil {
		ev.Payload["questions"] = questions
	}
	return key, ev
}

// notifyTurnEndOnQuestion tells the end of a turn that leaves a question open as that question, so
// the member is not told twice that the session waits for them. ended is the turn's answer-ready
// event and endKey the key it is told once under. false: no question is open, or nothing was told.
func notifyTurnEndOnQuestion(m session.Meta, end agents.TurnEnd, endKey string, ended notice.Event) bool {
	if m.Kind != session.KindCodex {
		return false
	}
	id := codex.OpenQuestionID(m)
	var questions json.RawMessage
	if left := end.Question; left != nil {
		id = left.ID
		questions, _ = json.Marshal(left.Questions)
	}
	if id == "" {
		return false
	}
	key, q := CodexQuestionNotice(m, id, questions)
	if body, ok := ended.Payload["body"]; ok {
		q.Payload["body"] = body
	}
	// Once more after an error: told as an ordinary end, the question would follow as a second event.
	return notice.PutTurnEnd(endKey, key, q, ended) == nil || notice.PutTurnEnd(endKey, key, q, ended) == nil
}
