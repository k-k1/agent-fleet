package sessionx

import (
	"encoding/json"
	"net/http"
	"net/url"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A hook is a process of its own: a change of conversation it cannot write goes to the Agent, which
// holds it in memory and writes it later (claude/unsaved.go).

func init() { claude.HandOffSwitch = handOffSwitch }

type switchHandOff struct {
	Live   string `json:"live"`
	Source string `json:"source,omitempty"`
	At     int64  `json:"at"` // Unix nanoseconds, when the hook process started
}

type switchHeld struct {
	Held bool `json:"held"`
}

func handOffSwitch(name, live, source string, at time.Time) bool {
	body, err := json.Marshal(switchHandOff{Live: live, Source: source, At: at.UnixNano()})
	if err != nil {
		return false
	}
	out, err := mcpx.AgentPOST("/sessions/"+url.PathEscape(name)+"/conversation-switch", body)
	var res switchHeld
	return err == nil && json.Unmarshal([]byte(out), &res) == nil && res.Held
}

// HandleClaudeConversation is POST /sessions/{name}/conversation-switch, for the hook processes of this
// Workspace only: the Control Plane does not proxy it. The id passes the same checks as one a hook
// records itself.
func HandleClaudeConversation(w http.ResponseWriter, r *http.Request) {
	var body switchHandOff
	if !httpx.DecodeJSON(w, r, &body) {
		return
	}
	name := r.PathValue("name")
	m, ok := session.ReadMeta(name)
	saver, saves := AgentOf(m.Kind).(agents.ConversationSaver)
	if !ok || !saves {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	held := saver.HoldConversationSwitch(m, body.Live, body.Source, time.Unix(0, body.At))
	httpx.WriteJSON(w, http.StatusOK, switchHeld{Held: held})
}

// conversationUnsaved is the list's answer for m, and one of the polls that write a held change.
func conversationUnsaved(m session.Meta) string {
	if saver, ok := AgentOf(m.Kind).(agents.ConversationSaver); ok {
		return saver.SaveConversation(m)
	}
	return ""
}
