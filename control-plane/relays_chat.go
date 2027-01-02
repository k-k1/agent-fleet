package main

import "time"

// chatRelays are the assistant chat routes (docs/log/19) that the plain relay serves. The routes
// that wait on a model go through the held stream proxy and stay in registerChatRoutes.
var chatRelays = []agentRelay{
	{route: "GET /api/chat/conversations"},
	{route: "POST /api/chat/conversations"},
	{route: "GET /api/chat/conversations/{id}"},
	{route: "PATCH /api/chat/conversations/{id}"},
	{route: "POST /api/chat/conversations/{id}/title/suggest"},   // preview-only AI title suggestion (chat_title.go, Agent-side)
	{route: "POST /api/chat/conversations/{id}/suggest-replies"}, // LLM reply suggestion v2 (chat_suggest_reply.go, Agent-side)
	{route: "DELETE /api/chat/conversations/{id}"},
	{route: "POST /api/chat/conversations/{id}/lock"}, // deletion lock (docs/log/45)
	{route: "POST /api/chat/conversations/{id}/messages"},
	{route: "POST /api/chat/conversations/{id}/stop"}, // cancel a detached in-flight turn
	{route: "GET /api/chat/conversations/{id}/plan"},  // read the work plan (docs/log/33 stage 5)
	{route: "PUT /api/chat/conversations/{id}/plan"},  // hand-edit the work plan (docs/log/33 stage 5)
	{route: "POST /api/chat/conversations/{id}/paste-image"},
	{route: "GET /api/chat/conversations/{id}/pasted/{file}"},
}

// assistantRelays are the assistant templates (docs/log/19 Q2): configurable chat personas,
// proxied verbatim.
var assistantRelays = []agentRelay{
	{route: "GET /api/assistants"},
	{route: "POST /api/assistants"},
	{route: "GET /api/assistants/{id}"},
	{route: "PUT /api/assistants/{id}"},
	{route: "DELETE /api/assistants/{id}"},
	{route: "POST /api/assistant/read", passive: true},         // the newest message of the main conversation the member has seen (ADR 0159)
	{route: "GET /api/assistant/messages/{id}", passive: true}, // a summary that is being written
	// The draft of a source's proposal, for the launch dialog that opens.
	{route: "GET /api/assistant/drafts/{message}/{key}", passive: true},
	{route: "POST /api/assistant/screen", passive: true}, // the sessions the member has on screen, so that no message is about them
	{route: "GET /api/assistant/voice", passive: true},
	// The Control Plane records the pause switch and the hour on the way (registerAssistantFactRoutes).
	{route: "POST /api/assistant/voice", sign: signBody, wrapped: true},
	// "Later" and "Not needed". Signed, so that nothing in the workspace hides what waits.
	{route: "POST /api/assistant/hide", passive: true, sign: signBody},
	// The MCP sources of the Assistant (ADR 0159 decision 7). The writes are signed: running a call by
	// hand and saving it are the member's alone.
	{route: "GET /api/assistant/servers", passive: true},
	{route: "POST /api/assistant/servers/switch", passive: true, sign: signBody},
	{route: "POST /api/assistant/servers/words", passive: true, sign: signBody},
	{route: "POST /api/assistant/servers/allow", passive: true, sign: signBody},
	{route: "POST /api/assistant/servers/stop", passive: true, sign: signBody},
	{route: "GET /api/assistant/sources", passive: true},
	{route: "POST /api/assistant/sources/tools", passive: true, sign: signBody},
	{route: "POST /api/assistant/sources/run", passive: true, sign: signBody},
	{route: "POST /api/assistant/sources/save", passive: true, sign: signBody},
	{route: "POST /api/assistant/sources/delete", passive: true, sign: signBody},
	// The member's press on an option of a session's question. Its receipt is the answer's own.
	{route: "POST /api/assistant/answer", audit: auditAs("session.answer", nil), auditAnswer: assistantAnswered, auditReceipt: true,
		auditAnswerBudget: time.Minute, sign: signBody, wrapped: true},
	// The member's one press on a proposed start. A replay of the answer is one row: the receipt is the start's own.
	{route: "POST /api/assistant/start", audit: auditAs("session.create", nil), auditAnswer: assistantStarted, auditReceipt: true,
		auditAnswerBudget: 3 * time.Minute, sign: signBody, wrapped: true},
}
