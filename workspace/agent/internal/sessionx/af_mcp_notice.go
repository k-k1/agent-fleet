package sessionx

// The af-mcp-missing notice (#5803): a codex Managed thread whose af MCP server failed to start
// runs on without any af_* tool, and neither the session nor the session that started it could
// tell. A child in that state cannot answer its parent, call af_report or set a watch; its
// parent only learned of it from the stalled-tree notice and get_session_output.
//
// The codex driver reports the failure once per thread (codex.AFServerFailed). This tells the
// session itself, so the missing tools show on the session and its model stops reaching for
// them, and the parent that started it with create_session, which is the one left waiting.
// Both are Agent notices (origin notice), and each is tried once, or again while the target's
// folder is being deleted.
//
// The failure usually arrives while the session is still being created: the driver opens the
// thread before the create writes the meta and before it sends the first prompt. So the parent
// is told once the meta can be read (it names the parent), and the session itself only once its
// first turn has started. A notice queued ahead of the launch task would run first and could end
// the turn a parent's idle watch is waiting for. A session that is not running then is not
// started for this: delivery goes to a live runtime only (injectLiveSessionPrompt).

import (
	"log"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Seams: tests capture the sends, stage liveness and turn starts, and step the clock.
var (
	afMissingInject      = injectLiveSessionPrompt
	afMissingAlive       = SessionAlive
	afMissingTurnStarted = func(m session.Meta) bool {
		return status.LastTurnStart(session.UUID(m.Dir, m.Name)) != ""
	}
	afMissingSleep = time.Sleep
	afMissingPoll  = 3 * time.Second
	// afMissingWait bounds the wait for the meta and the first turn. A session nobody gives a
	// first prompt for this long keeps the failure in the Agent log only.
	afMissingWait = 30 * time.Minute
	// afMissingDownFor is how long the session may look not running before the notice is
	// dropped. The codex driver reports the failure before its resume has marked the handle
	// alive, and the rest of that resume waits up to 10 s on thread/settings/update; this covers
	// it three times over, so only a session that stays down is taken as stopped.
	afMissingDownFor = 30 * time.Second
)

func init() { codex.AFServerFailed = tellAFServerMissing }

// tellAFServerMissing runs on a goroutine of its own (codex.reportAFFailure), so it may wait.
func tellAFServerMissing(name, server, reason string) {
	// The parent is read once, the first time the session is seen running, and told from then on
	// whatever the session does: a notice held back by a delete must not be lost with the child.
	parent, parentKnown := "", false
	parentDone, selfDone := false, false
	downSince := time.Duration(-1)
	for waited := time.Duration(0); ; waited += afMissingPoll {
		m, ok := session.ReadMeta(name)
		up := ok && afMissingAlive(m)
		if up && !parentKnown {
			parent, parentKnown = stalledTreeParent(m), true
			parentDone = parent == ""
		}
		if parentKnown && !parentDone {
			parentDone = sendAFMissingNotice(parent, afMissingParentNotice(name, server, reason), afMissingData(reason, name))
		}
		switch {
		case up:
			downSince = -1
			if !selfDone && afMissingTurnStarted(m) {
				selfDone = sendAFMissingNotice(name, afMissingSelfNotice(server, reason), afMissingData(reason))
			}
		case ok && !selfDone:
			// The failure can arrive while resumeThread still holds the handle short of alive,
			// so a look is not proof; a session that stays down was stopped.
			if downSince < 0 {
				downSince = waited
			}
			if waited-downSince >= afMissingDownFor {
				log.Printf("af-mcp-missing notice: %s: not running, not told", name)
				selfDone = true
				parentDone = parentDone || !parentKnown // never seen running, so nobody waits for it
			}
		}
		if parentDone && selfDone {
			return
		}
		if waited >= afMissingWait {
			log.Printf("af-mcp-missing notice: %s: gave up waiting (parent done: %v, told itself: %v)", name, parentDone, selfDone)
			return
		}
		afMissingSleep(afMissingPoll)
	}
}

// sendAFMissingNotice tries the notice once, and reports whether that was the last try: only a
// folder being deleted is worth another, because a delete that gives up leaves the session running.
func sendAFMissingNotice(to, text string, n *transcript.Notice) (done bool) {
	m, ok := session.ReadMeta(to)
	if !ok || !afMissingAlive(m) {
		log.Printf("af-mcp-missing notice: %s: not running, not told", to)
		return true
	}
	// Recorded before the send so the mirror badges the turn from its first poll.
	recordNotice(to, text, n)
	if err := afMissingInject(to, text, agents.Origin{Kind: agents.OriginNotice}); err != nil {
		if refusedForDelete(err) {
			return false
		}
		log.Printf("af-mcp-missing notice: %s: not delivered: %v", to, err)
		return true
	}
	recordFleetGraphInstruct(to, TurnSourceNotice, "", "", text)
	return true
}

// afMissingData is either notice as data. child is empty for the session's own.
func afMissingData(reason string, child ...string) *transcript.Notice {
	return &transcript.Notice{Kind: transcript.NoticeAFMissing, Sessions: child, Detail: prFeedbackText(reason, 300)}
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
