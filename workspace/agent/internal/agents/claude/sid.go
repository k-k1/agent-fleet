package claude

import (
	"os"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Ledger of slot sid → the session id claude is actually writing the conversation under.
//
// We always launch claude with `--session-id <deterministic sid>`, so normally this ledger
// stays empty and both the transcript's location and the status key can remain the
// deterministic sid. It only diverges when claude recreates its session itself:
//
//	Several operations make claude relaunch itself (switching to the full-screen TUI with
//	/tui, the restart after sign-in, a model switch). That relaunch argv is rebuilt from
//	the configuration flags alone, and --session-id and --name structurally cannot appear
//	in it. Measured on 2.1.239: the live process's argv was
//	  claude.exe --allow-dangerously-skip-permissions --model opus --permission-mode bypassPermissions
//	while the launch command had both --session-id and --name. Having lost --session-id,
//	claude starts a blank conversation under a new random id, so the deterministic sid's
//	jsonl never appears again. Watching only the deterministic sid leaves the mirror stuck
//	at "no conversation yet" while hook-derived status is written under the other id, and
//	the session vanishes entirely from the Console.
//
// The deterministic sid stays AF's slot key (status, pending payloads, pasted images, …)
// and only "which id claude is writing under right now" is tracked here, with the same
// mechanism (agents.SidStore) codex/opencode have had from the start.
var sids = agents.NewSidStore("claude-sid")

// LiveSID returns the session id claude is actually writing under for our slot —
// slot itself in the normal case.
//
// The conversation ledger's current id is taken as it is, log or no log (chain.go). The sid ledger
// alone, from before it, counts only while its id has a log, so a stale entry does no harm.
func LiveSID(slot string) string {
	live, _, _ := snapshot(slot)
	return live
}

// NormalizeHookSID maps the session_id a claude hook announced back onto our slot sid,
// recording the mapping when claude has drifted onto an id of its own.
//
// The clue is AF_SESSION_NAME. It is handed over as the tmux session's env
// (session_tmux.go), so it survives into hooks running as children even when claude
// relaunches itself (measured: the post-drift process still had AF_SESSION_NAME). A claude
// outside AF's control (one the user started themselves) has no AF_SESSION_NAME, so its
// hooks pass straight through. A claude started from inside the session does inherit it, so
// before recording a drift the hook's process chain is checked against the session's pane
// (hookOriginOf), and a nested claude's hooks pass through the same way.
func NormalizeHookSID(live string) string { return NormalizeHookStartSID(live, "") }

// NormalizeHookStartSID is NormalizeHookSID for a SessionStart hook, whose source says how the
// conversation it announces began (moveConversation). "" means the hook is late, or its conversation
// could be neither recorded nor handed to the Agent, and the caller does nothing.
func NormalizeHookStartSID(live, source string) string {
	slot, name := hookSlotSID()
	if live == "" || slot == "" {
		return live
	}
	if slot == live {
		// No drift. Clear any earlier entry: once a relaunch has put --session-id back in
		// effect, still pointing at the old id would resume that one instead.
		if recordedID(slot) != slot {
			switch moveConversation(slot, live, source) {
			case moveStale:
				return ""
			case moveFailed:
				if !HandOffSwitch(name, live, source, hookStartedAt) {
					return ""
				}
			}
		}
		return live
	}
	// A claude started from inside the session inherits AF_SESSION_NAME too; its id is its
	// own conversation, not a drift of ours (hook_origin.go). Checked only here, past the
	// equal-id return, so the ordinary hook pays no tmux call.
	if hookOriginOf(name) == hookOriginNested {
		return live
	}
	switch moveConversation(slot, live, source) {
	case moveStale:
		return ""
	case moveFailed:
		if !HandOffSwitch(name, live, source, hookStartedAt) {
			return ""
		}
	case moveForeign:
		return slot
	}
	// This IS the drift ADR 0096 decision 13 names: claude relaunched itself, --session-id
	// dropped out of argv, and it is now writing under a fresh random id. `live` is exactly
	// what LiveSID() will resolve from here on, so it is also exactly what a birth row's
	// own `conv` field is supposed to carry — the fleet graph's fork edges need the same
	// event to know the lane's id changed mid-life.
	fleetgraph.RecordConvID(name, live)
	return slot
}

// hookSlotSID resolves the slot sid (session.UUID) and session NAME of the session this
// hook process belongs to. Both empty ("", "") when it cannot be resolved.
func hookSlotSID() (slot, name string) {
	name = os.Getenv("AF_SESSION_NAME")
	if name == "" {
		return "", ""
	}
	m, ok := session.ReadMeta(name)
	if !ok || m.Kind != session.KindClaude {
		return "", ""
	}
	return session.UUID(m.Dir, m.Name), name
}
