package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistants"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
)

// TestHandleAssistantTurnTagsSchedule: a scheduled fire stores its prompt as a user message
// attributed to the schedule, so the Console does not offer it back as the member's own input
// in the composer's ↑ history.
func TestHandleAssistantTurnTagsSchedule(t *testing.T) {
	withTempHome(t)
	stubChatProvider(t, "claude", fakeChatProv{reply: "朝の点検は異常なし"})
	conv := &chatx.ChatConversation{
		ID: chatx.RandUUID(), Agent: "claude", Tools: assistants.ToolsAFWrite, AssistantID: "operator",
		Messages: []chatx.ChatMessage{},
	}
	if err := chatx.SaveConv(conv); err != nil {
		t.Fatal(err)
	}

	body := `{"conv":"` + conv.ID + `","prompt":"朝の点検"}`
	rec := httptest.NewRecorder()
	handleAssistantTurn(rec, httptest.NewRequest(http.MethodPost, "/assistant-turns", strings.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body)
	}

	c, err := chatx.LoadConv(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Messages) != 2 || c.Messages[0].Role != "user" || c.Messages[0].Source != "schedule" {
		t.Fatalf("messages = %+v, want a user turn with source=schedule first", c.Messages)
	}
}

// TestHandleChatSendSource: a client cannot attribute its own message. Any source in the body,
// the retired "handoff" included, is ignored and the turn still runs.
func TestHandleChatSendSource(t *testing.T) {
	withTempHome(t)
	stubChatProvider(t, "claude", fakeChatProv{reply: "了解"})
	for name, handle := range map[string]http.HandlerFunc{"messages": chatx.HandleChatSend, "stream": chatx.HandleChatStream} {
		for _, source := range []string{"handoff", "discord", ""} {
			conv := &chatx.ChatConversation{ID: chatx.RandUUID(), Agent: "claude", Messages: []chatx.ChatMessage{}}
			if err := chatx.SaveConv(conv); err != nil {
				t.Fatal(err)
			}
			body := `{"content":"引き継いで","source":"` + source + `"}`
			req := httptest.NewRequest(http.MethodPost, "/chat/conversations/"+conv.ID+"/"+name, strings.NewReader(body))
			req.SetPathValue("id", conv.ID)
			rec := httptest.NewRecorder()
			handle(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s source=%q: status = %d body=%s", name, source, rec.Code, rec.Body)
			}
			c, err := chatx.LoadConv(conv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(c.Messages) != 2 || c.Messages[0].Role != "user" || c.Messages[0].Source != "" || c.Messages[1].Role != "assistant" {
				t.Fatalf("%s source=%q: messages = %+v, want a user turn with no source and a reply", name, source, c.Messages)
			}
		}
	}
}
