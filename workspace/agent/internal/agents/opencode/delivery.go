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
//
// The row keeps the text as pasted (session_message.data.text, session_inbox.payload.text), except
// that ANSI sequences are stripped, CR LF arrives as two LFs, a folded paste is trimmed and gets a
// trailing space, and a paste that is only media file paths becomes "[Image 1]" or the SVG's own
// text (the TUI's paste handler).

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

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

// SetProbeTimeoutForTest raises the budget for tests that need a real pane to answer on a loaded
// host: a probe that runs out of it reads as "cannot tell".
func SetProbeTimeoutForTest(d time.Duration) (restore func()) {
	old := probeTimeout
	probeTimeout = d
	return func() { probeTimeout = old }
}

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
// turn is running, the store or the pane cannot be read, or the pane's opencode may write another
// store. When in doubt the session stays as it is.
func InputSeen(m session.Meta, mark string) (seen, known bool) {
	since, err := strconv.ParseInt(mark, 10, 64)
	if err != nil || m.DriverKind() == session.DriverManaged {
		return false, false
	}
	return judgeInput(m, since, "")
}

// PromptSeen is agents.LiveStateTraits.PromptSeen: InputSeen for one send, identified by its text,
// so another prompt entering the conversation is not taken for it. prompt is what was pasted and
// since the clock before that. A different input in the slot's conversation reads as "not
// seen" even while its turn runs: an accepted prompt is in the store at once, queued or not.
func PromptSeen(m session.Meta, since time.Time, prompt string) (seen, known bool) {
	if m.DriverKind() == session.DriverManaged || comparableText(prompt) == "" {
		return false, false
	}
	return judgeInput(m, since.UnixMilli(), prompt)
}

// InitialPromptSeen is agents.LiveStateTraits.InitialPromptSeen: PromptSeen for a create's first
// prompt, held to the slot's own conversation. A shared-serve launch records its id before the TUI
// starts, so only that one counts: the same text sent in another conversation of the directory
// must not call a swallowed launch prompt delivered. A --standalone pane records no id, so there a
// conversation no other slot holds, opened no earlier than the slot, counts. It never reports a
// known negative: a first prompt not found stays unknown.
func InitialPromptSeen(m session.Meta, since time.Time, _, prompt string) (seen, known bool) {
	want := comparableText(prompt)
	if m.DriverKind() == session.DriverManaged || want == "" {
		return false, false
	}
	db, err := openV2Store()
	if err != nil {
		return false, false
	}
	defer db.Close()
	at := since.UnixMilli()
	rows, err := db.Query(inputSinceQuery, at, at)
	if err != nil {
		return false, false
	}
	defer rows.Close()
	recorded := sids.Read(session.UUID(m.Dir, m.Name))
	var others map[string]bool
	var opened int64
	if recorded == "" {
		others, opened = otherSlotSessions(m.Name), metaCreatedMs(m)
	}
	for rows.Next() {
		var id, dir, typ, body string
		var created int64
		if err := rows.Scan(&id, &created, &dir, &typ, &body); err != nil {
			return false, false
		}
		own := id == recorded
		if recorded == "" {
			own = dir == m.CWD() && !others[id] && created >= opened
		}
		if !own || typ != "user" {
			continue
		}
		if matches, _ := carriesPrompt(body, want); matches {
			return true, true
		}
	}
	return false, false
}

// inputFound is what the store holds since a time, seen from one slot.
type inputFound int

const (
	inputNone   inputFound = iota // nothing that could be the prompt
	inputOwn                      // the prompt (any input, when none is named)
	inputOther                    // the slot's conversation took something else
	inputUnsure                   // something that may be it and cannot be told
)

// judgeInput turns the store's answer into seen / known. A positive row stands on its own; a
// negative needs the store to be the one the pane's opencode writes, and, with no input at all,
// no turn under way.
func judgeInput(m session.Meta, since int64, prompt string) (seen, known bool) {
	found := storeInputSince(m, since, prompt)
	if found == inputOwn || found == inputUnsure {
		seen = found == inputOwn
		return seen, seen
	}
	if !writerStoreIsRead(m) {
		return false, false
	}
	if found == inputNone {
		if running, ok := turnRunning(m); running || !ok {
			return false, false
		}
	}
	// Those probes take time; a negative has to be as of after them, or a prompt taken meanwhile
	// by a turn already over would be called lost.
	found = storeInputSince(m, since, prompt)
	if found == inputOwn || found == inputUnsure {
		seen = found == inputOwn
		return seen, seen
	}
	return false, true
}

// paneEnviron is the environment the launch pane's process started with. A var so tests need
// neither tmux nor /proc.
var paneEnviron = func(name string) ([]string, bool) {
	pid, ok := tmuxx.LaunchPanePID(name)
	if !ok {
		return nil, false
	}
	env := processEnviron("/proc", pid)
	return env, len(env) > 0
}

// writerStoreIsRead reports that dbPath is the database the prompt would be written to. The pane
// inherits the tmux server's environment, which can differ from the Agent's, and the shared serve
// inherits the Agent's: a store left behind at the default place would answer "nothing" for
// everything, so both have to point there.
func writerStoreIsRead(m session.Meta) bool {
	if !storeAtDefault(os.Environ()) {
		return false
	}
	env, ok := paneEnviron(m.Name)
	return ok && storeAtDefault(env)
}

// storeAtDefault reports that an opencode started with environ writes dbPath.
func storeAtDefault(environ []string) bool {
	vars := map[string]string{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		vars[k] = v
	}
	root := vars["XDG_DATA_HOME"]
	if root == "" {
		root = filepath.Join(vars["HOME"], ".local", "share")
	}
	// OPENCODE_DB renames the database itself (2.5.1).
	return vars["OPENCODE_DB"] == "" && filepath.Clean(root) == filepath.Join(paths.HomeDir(), ".local", "share")
}

// inputSinceQuery lists the root conversations holding input written since a time (epoch ms,
// bound twice), with each input's body. Only what a person or a sender put in: an assistant or
// idle row is the previous turn's tail, a model switch and the other inbox kinds are not prompts.
// Driven from the rows, so the message time index bounds it rather than the size of the store (the
// contract test pins the plan; the inbox holds only what still waits).
const inputSinceQuery = `SELECT s.id, s.time_created, s.directory, x.type, x.body
	FROM (SELECT session_id, type, data AS body FROM session_message WHERE time_created >= ? AND type IN ('user', 'shell')
		UNION ALL SELECT session_id, type, payload FROM session_inbox WHERE time_created >= ? AND type = 'user') x
	CROSS JOIN session_v2 s ON s.id = x.session_id
	WHERE s.parent_id IS NULL OR s.parent_id = ''`

// storeInputSince looks for input written at or after since in every root conversation. With no
// prompt named, any input in a conversation the slot's pane took is the answer, and input only in
// others cannot be told. Only the recorded id and a conversation opened since are taken as the
// slot's: a guess at an older one could be anybody's. With a prompt, its text decides: a matching
// row in an older conversation of the slot's directory that no other slot holds is also this send.
func storeInputSince(m session.Meta, since int64, prompt string) inputFound {
	db, err := openV2Store()
	if err != nil {
		return inputUnsure
	}
	defer db.Close()
	rows, err := db.Query(inputSinceQuery, since, since)
	if err != nil {
		return inputUnsure
	}
	defer rows.Close()
	// The id recorded for this slot is its own even when an older slot still records it too.
	recorded := sids.Read(session.UUID(m.Dir, m.Name))
	want := comparableText(prompt)
	var others map[string]bool // read only when there is a row to judge
	found := inputNone
	for rows.Next() {
		var id, dir, typ, body string
		var created int64
		if err := rows.Scan(&id, &created, &dir, &typ, &body); err != nil {
			return inputUnsure
		}
		if others == nil {
			others = otherSlotSessions(m.Name)
		}
		unclaimed := !others[id] && dir == m.CWD()
		own := id == recorded || (unclaimed && created >= since)
		if prompt == "" {
			if own {
				return inputOwn
			}
			found = inputUnsure
			continue
		}
		matches, readable := false, true // a shell row is never the pasted prompt
		if typ == "user" {
			matches, readable = carriesPrompt(body, want)
		}
		switch {
		case matches && (id == recorded || unclaimed):
			return inputOwn
		case matches || !readable || mayBecomeAttachment(prompt):
			found = inputUnsure
		case own && found == inputNone:
			found = inputOther
		}
	}
	if rows.Err() != nil {
		return inputUnsure
	}
	return found
}

// carriesPrompt reports that a row's text is the prompt, or holds it: a draft left in the composer
// is submitted with it. A short prompt has to be the whole text, or "ok" would match anything.
// readable=false for a row with no text where opencode 2.5.1 keeps it: after a change of its
// private schema, "not this prompt" would call every send lost.
func carriesPrompt(body, want string) (matches, readable bool) {
	var row struct {
		Text *string `json:"text"`
	}
	if json.Unmarshal([]byte(body), &row) != nil || row.Text == nil {
		return false, false
	}
	got := comparableText(*row.Text)
	return got == want || (len([]rune(want)) >= 16 && strings.Contains(got, want)), true
}

// comparableText drops what a paste does not keep: ANSI sequences, control characters and all
// whitespace.
func comparableText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, agents.AnsiRe.ReplaceAllString(s, ""))
}

// mayBecomeAttachment reports a prompt opencode may store as something other than its text: one
// that ends in a media file name, which the paste handler loads when the whole paste is file paths.
func mayBecomeAttachment(prompt string) bool {
	p := strings.TrimRight(strings.TrimSpace(prompt), `'"`)
	switch strings.ToLower(filepath.Ext(p)) {
	case ".avif", ".gif", ".jpeg", ".jpg", ".m4v", ".mov", ".mp4", ".pdf", ".png", ".svg", ".webp":
		return true
	}
	return false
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
