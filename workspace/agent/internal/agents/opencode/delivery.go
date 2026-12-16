package opencode

// Delivery evidence for a Terminal session (issue #6398). A prompt typed into the TUI can be
// lost (a boot screen, no provider configured, a swallowed Enter) with no error anywhere, and
// the send has already marked the session working: nothing then ever ends it. opencode itself
// records an accepted prompt at once, so its absence is the evidence.
//
// Measured on 2.5.1 (--standalone, stub provider): a submit writes the user message to
// session_message within about 0.4 s, before the model answers. One typed while a turn runs waits
// in session_inbox and becomes a message when the turn ends. Both modes write the same
// opencode.db, the shared serve included, so the store is read for both: a --standalone pane's
// server cannot be asked at all.

import (
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// inputWindow is how long after the "working" write a prompt may be missing from both the store
// and the status record before it counts as not delivered. The measured write takes under half a
// second; the rest is for a loaded host, and a prompt that lands later is reported by the plugin.
const inputWindow = 30 * time.Second

// capturePane is tmuxx.CapturePane, replaceable by tests.
var capturePane = tmuxx.CapturePane

// TurnMark is agents.LiveStateTraits.TurnMark, for delivery only: the clock before the keys go
// in. ok=false for Managed (the driver reports its own turns) and while a turn already runs: the
// prompt typed then is queued behind it, and that turn's end settles the state.
func TurnMark(m session.Meta) (string, bool) {
	if m.DriverKind() == session.DriverManaged || turnRunning(m) {
		return "", false
	}
	return strconv.FormatInt(time.Now().UnixMilli(), 10), true
}

// InputSeen is agents.LiveStateTraits.InputSeen: whether opencode accepted a prompt at or after
// mark. Seen means a message or queued input in the slot's conversation, or in a conversation
// opened since (the first prompt of a fresh slot, or one typed after /new). A model or agent
// switch is not input. known=false when the
// store cannot be read, and when nothing is there but a turn is running: when in doubt the
// session stays as it is.
func InputSeen(m session.Meta, mark string) (seen, known bool) {
	since, err := strconv.ParseInt(mark, 10, 64)
	if err != nil || m.DriverKind() == session.DriverManaged {
		return false, false
	}
	seen, known = storeInputSince(m, since)
	if known && !seen && turnRunning(m) {
		return false, false
	}
	return seen, known
}

// storeInputSince looks for a row written at or after since (epoch ms).
func storeInputSince(m session.Meta, since int64) (seen, known bool) {
	// The slot's own conversation; "" when it has none yet. An error other than that leaves the
	// question open.
	info, err := storeSession(m)
	if err != nil {
		return false, false
	}
	own := ""
	if info != nil {
		own = info.ID
	}
	db, err := openV2Store()
	if err != nil {
		return false, false
	}
	defer db.Close()
	// A conversation record alone is not evidence: only a row in it is.
	const conversations = `(session_id = ? OR session_id IN (SELECT id FROM session_v2
		WHERE directory = ? AND (parent_id IS NULL OR parent_id = '') AND time_created >= ?))`
	var n int
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM session_message WHERE time_created >= ?
			AND type NOT IN ('model-switched', 'agent-switched') AND `+conversations+`)
		OR EXISTS(SELECT 1 FROM session_inbox WHERE time_created >= ? AND `+conversations+`)`,
		since, own, m.CWD(), since, since, own, m.CWD(), since).Scan(&n)
	if err != nil {
		return false, false
	}
	return n != 0, true
}

// turnRunning reports a turn under way: the shared serve lists the session as running or waiting
// on a form, or the pane's footer offers to interrupt one (a --standalone pane has only that).
func turnRunning(m session.Meta) bool {
	switch LiveState(m) {
	case "working", "question":
		return true
	}
	return paneRunning(capturePane(session.TmuxName(m.Name)))
}

// paneRunning reads the line under the composer: "esc interrupt" while a turn runs, "esc again to
// interrupt" after the first Esc. Only the tail is read, so the words in a reply do not count.
func paneRunning(pane string) bool {
	tail := agents.PaneTail(pane, 3)
	return strings.Contains(tail, "esc interrupt") || strings.Contains(tail, "esc again to interrupt")
}
