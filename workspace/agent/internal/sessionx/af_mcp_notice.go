package sessionx

// The af-mcp-missing notice (#5803): a codex Managed thread whose af MCP server failed to start
// runs on without any af_* tool, and neither the session nor the session that started it could
// tell. A child in that state cannot answer its parent, call af_report or set a watch; its
// parent only learned of it from the stalled-tree notice and get_session_output.
//
// The codex driver reports the failure once per thread (codex.AFServerFailed). This tells the
// session itself, so the missing tools show on the session and its model stops reaching for
// them, and the parent that started it with create_session, which is the one left waiting.
// Both are Agent notices (origin notice), sent once and not retried: a session that refuses a
// notice right now (a question open, a stop booked) still has the failure in the Agent log.

import (
	"log"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Seams: tests capture the sends and stage liveness.
var (
	afMissingInject = injectSessionPrompt
	afMissingAlive  = SessionAlive
)

func init() { codex.AFServerFailed = tellAFServerMissing }

func tellAFServerMissing(name, server, reason string) {
	m, ok := session.ReadMeta(name)
	if !ok {
		return
	}
	sendAFMissingNotice(name, afMissingSelfNotice(server, reason))
	if parent := stalledTreeParent(m); parent != "" {
		sendAFMissingNotice(parent, afMissingParentNotice(name, server, reason))
	}
}

// sendAFMissingNotice tells a live session only: a Managed injection resumes a stopped one, and
// a parent someone stopped is not woken for this.
func sendAFMissingNotice(to, text string) {
	m, ok := session.ReadMeta(to)
	if !ok || !afMissingAlive(m) {
		log.Printf("af-mcp-missing notice: %s: not running, not told", to)
		return
	}
	// Recorded before the send so the mirror badges the turn from its first poll.
	recordInjection(to, text, TurnSourceNotice)
	if err := afMissingInject(to, text, agents.Origin{Kind: agents.OriginNotice}); err != nil {
		log.Printf("af-mcp-missing notice: %s: not delivered: %v", to, err)
		return
	}
	recordFleetGraphInstruct(to, TurnSourceNotice, "", "", text)
}

const afMissingOpen = "[agent-fleet:notice kind=af-mcp-missing reply=none] "

// afMissingSelfNotice is typed into the session whose thread lost the server.
func afMissingSelfNotice(server, reason string) string {
	return afMissingOpen + "This session's Agent Fleet MCP server (" + server + ") failed to start, so " +
		"its af_* tools (af_report, send_to_peer_session, watch and the rest) are not available in this " +
		"session: " + oneLineText(reason) + ". Do not wait for them to appear. Put what you would have sent " +
		"through them in your final answer instead. This is an automated notice, sent once."
}

// afMissingParentNotice is typed into the session that started it with create_session.
func afMissingParentNotice(child, server, reason string) string {
	return afMissingOpen + "Your child session " + child + " runs without its Agent Fleet MCP server (" +
		server + " failed to start: " + oneLineText(reason) + "). It has no af_* tools, so it cannot send you " +
		"peer messages, call af_report or set watches, and any report it owes you arrives only in its " +
		"output. Read it with get_session_output(" + child + ") once it is idle; a watch on " +
		"fleet.session.idle still works. This is an automated notice, sent once."
}
