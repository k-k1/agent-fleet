package main

import (
	"encoding/json"
	"net/http"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

func handleNotifications(w http.ResponseWriter, _ *http.Request) {
	// Codex has no question hook: detect its pending request_user_input from the
	// rollout tail at sync time and latch by call id.
	for _, m := range session.ListMetas() {
		if m.Kind != session.KindCodex || m.Archived {
			continue
		}
		if callID := codex.PendingQuestionID(m); callID != "" {
			questions, _ := codex.PendingInteraction(m.Name) // the live driver handle's, no resume
			key, ev := sessionx.CodexQuestionNotice(m, callID, questions)
			_ = notice.PutOnce(key, ev)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"notifications": notice.List()})
}

func handleNotificationsAck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	notice.Ack(in.IDs)
	w.WriteHeader(http.StatusNoContent)
}
