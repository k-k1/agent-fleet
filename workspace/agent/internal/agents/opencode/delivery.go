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
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// inputWindow is how long after the "working" write a prompt may be missing from both the store
// and the status record before it counts as not delivered. The measured write takes under half a
// second; the rest is for a loaded host, and a prompt that lands later is reported by the plugin.
const inputWindow = 30 * time.Second

// capturePane is tmuxx.CapturePane, replaceable by tests.
// probeTimeout bounds the look for a running turn (the serve and the pane together). TurnMark
// runs while the send holds the composer lock, so neither may hold it for its own limit.
var probeTimeout = 2 * time.Second

// capturePane is the pane's text, "" when it cannot be read before ctx ends (which also kills the
// capture).
var capturePane = func(ctx context.Context, tn string) string {
	pane := tmuxx.SessionPaneID(tn)
	if pane == "" {
		return "" // tmux takes an empty target as the current pane, which is somebody else's
	}
	out, err := tmuxx.CapturePaneIDContext(ctx, pane)
	if err != nil {
		return ""
	}
	return out
}

// TurnMark is agents.LiveStateTraits.TurnMark, for delivery only: the clock before the keys go
// in. ok=false for Managed (the driver reports its own turns), while a turn already runs (the
// prompt typed then is queued behind it, and that turn's end settles the state) and when the pane
// cannot be read.
func TurnMark(m session.Meta) (string, bool) {
	if m.DriverKind() == session.DriverManaged {
		return "", false
	}
	if running, known := turnRunning(m); running || !known {
		return "", false
	}
	return strconv.FormatInt(time.Now().UnixMilli(), 10), true
}

// InputSeen is agents.LiveStateTraits.InputSeen: whether opencode accepted a prompt for this slot
// at or after mark. Seen means a user message or queued user input in the slot's conversation, or
// in one opened since in its directory that no other slot holds (the first prompt of a fresh
// slot, or one typed after /new). known=false whenever a negative could be wrong: input turned up
// in any other conversation (the pane may have been switched to it, whatever its directory), a
// turn is running, or the store or the pane cannot be read. When in doubt the session stays as
// it is.
func InputSeen(m session.Meta, mark string) (seen, known bool) {
	since, err := strconv.ParseInt(mark, 10, 64)
	if err != nil || m.DriverKind() == session.DriverManaged || storeMoved() {
		return false, false
	}
	if seen, known = storeInputSince(m, since); seen || !known {
		return seen, known
	}
	if running, ok := turnRunning(m); running || !ok {
		return false, false
	}
	// Those probes take time; a negative has to be as of after them, or a prompt taken meanwhile
	// by a turn already over would be called lost.
	return storeInputSince(m, since)
}

// storeMoved reports an XDG_DATA_HOME that sends opencode's database somewhere other than
// dbPath: a store left behind at the default place would then answer "nothing" for everything.
func storeMoved() bool {
	v := os.Getenv("XDG_DATA_HOME")
	return v != "" && filepath.Clean(v) != filepath.Join(paths.HomeDir(), ".local", "share")
}

// inputSinceQuery lists the root conversations holding input written since a time (epoch ms,
// bound twice). Only what a person or a sender put in: an assistant or idle row is the previous
// turn's tail, a model switch and the other inbox kinds are not prompts. Driven from the rows, so
// the message time index bounds it rather than the size of the store (the contract test pins the
// plan; the inbox holds only what still waits).
const inputSinceQuery = `SELECT s.id, s.time_created, s.directory
	FROM (SELECT session_id FROM session_message WHERE time_created >= ? AND type IN ('user', 'shell')
		UNION ALL SELECT session_id FROM session_inbox WHERE time_created >= ? AND type = 'user') x
	CROSS JOIN session_v2 s ON s.id = x.session_id
	WHERE s.parent_id IS NULL OR s.parent_id = ''`

// storeInputSince looks for input written at or after since in every root conversation: seen when
// it is in one the slot's pane took, known=false when it is only in others. Only the recorded id
// and a conversation opened since are taken as the slot's: a guess at an older one could be
// anybody's.
func storeInputSince(m session.Meta, since int64) (seen, known bool) {
	db, err := openV2Store()
	if err != nil {
		return false, false
	}
	defer db.Close()
	rows, err := db.Query(inputSinceQuery, since, since)
	if err != nil {
		return false, false
	}
	defer rows.Close()
	// The id recorded for this slot is its own even when an older slot still records it too.
	recorded := sids.Read(session.UUID(m.Dir, m.Name))
	var others map[string]bool // read only when there is a row to judge
	elsewhere := false
	for rows.Next() {
		var id, dir string
		var created int64
		if err := rows.Scan(&id, &created, &dir); err != nil {
			return false, false
		}
		if id == recorded {
			return true, true
		}
		if others == nil {
			others = otherSlotSessions(m.Name)
		}
		if !others[id] && created >= since && dir == m.CWD() {
			return true, true
		}
		elsewhere = true
	}
	if rows.Err() != nil || elsewhere {
		return false, false
	}
	return false, true
}

// otherSlotSessions is the conversations recorded for every opencode slot but name's.
func otherSlotSessions(name string) map[string]bool {
	out := map[string]bool{}
	for _, o := range session.ListMetas() {
		if o.Name == name || o.Kind != session.KindOpencode {
			continue
		}
		if id := sids.Read(session.UUID(o.Dir, o.Name)); id != "" {
			out[id] = true
		}
	}
	return out
}

// turnRunning reports a turn under way: the shared serve lists the session as running or waiting
// on a form, or the pane's footer offers to interrupt one (a --standalone pane has only that).
// known=false when the pane cannot be read and the serve does not say a turn runs, or neither
// answers within probeTimeout.
func turnRunning(m session.Meta) (running, known bool) {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	type answer struct{ running, known bool }
	out := make(chan answer, 1)
	capture := capturePane
	go func() {
		switch LiveState(m) {
		case "working", "question":
			out <- answer{true, true}
			return
		}
		pane := capture(ctx, session.TmuxName(m.Name))
		out <- answer{pane != "" && paneRunning(pane), pane != ""}
	}()
	select {
	case a := <-out:
		return a.running, a.known
	case <-ctx.Done():
		return false, false
	}
}

// paneRunning reads the line under the composer: "esc interrupt" while a turn runs, "esc again to
// interrupt" after the first Esc. Only the tail is read, so the words in a reply do not count.
func paneRunning(pane string) bool {
	tail := agents.PaneTail(pane, 3)
	return strings.Contains(tail, "esc interrupt") || strings.Contains(tail, "esc again to interrupt")
}
