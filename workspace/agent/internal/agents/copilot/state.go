package copilot

// Live state classification (working / question / idle) from the tail of events.jsonl. copilot
// has no status hook, so this is the only state source on the TUI route - the counterpart of
// agy's conversation-DB probe, and like it independent of TUI strings, which is what the
// false-idle lesson asks for. It stays consistent on the managed route too, because the child
// process writes the same file.
//
// The classification (based on the event order measured on v1.0.73):
//   - a permission.requested with no matching permission.completed -> "question" (waiting on
//     the permission menu or a plan-mode approval)
//   - a user.message / assistant.turn_start with no assistant.turn_end after it -> "working"
//     (a turn in progress; the gap before turn_start while routing is caught from user.message)
//   - a session.error that is a failure (isTurnError) closes the open turn: a turn that died
//     writes no turn_end, and without this it would read "working" forever; assistant output
//     after it (a retry) reopens it
//   - a subagent's events (event.AgentID) move none of the above: it keeps its own open turns,
//     which read "working" until they end; only its permission requests count like the parent's
//   - anything else -> "idle"
//   - no session id yet, or no file -> "" (starting up / unknown - the caller treats it as no
//     state)

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// tailWindow bounds how much of events.jsonl the poll reads. 128KB is a few turns' worth
// (measured: 3-60KB per turn); an open marker older than that has either been closed by a
// later turn or was displayed long ago.
const tailWindow = 128 * 1024

// LiveState classifies the session's live state ("" when unknowable).
func LiveState(m session.Meta) string {
	sid := SessionID(m)
	if sid == "" {
		return ""
	}
	return liveStateFromFile(EventsPath(sid))
}

func liveStateFromFile(path string) string {
	st, _ := liveStateDetailFromFile(path)
	return st
}

// PendingPermission returns the subject of an outstanding permission request ("" = not waiting
// on one, or it could not be read). Read by the docs/log/75 P5 carry-over so it can say what
// was being asked.
func PendingPermission(m session.Meta) (string, bool) {
	sid := SessionID(m)
	if sid == "" {
		return "", false
	}
	st, detail := liveStateDetailFromFile(EventsPath(sid))
	return detail, st == "question"
}

func liveStateDetailFromFile(path string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	var st, detail string
	var errTail bool
	if fi, err := f.Stat(); err == nil && fi.Size() > tailWindow {
		if _, err := f.Seek(fi.Size()-tailWindow, io.SeekStart); err == nil {
			// Reading from the middle, so the first line is probably truncated - drop it.
			br := bufio.NewReader(f)
			_, _ = br.ReadString('\n')
			st, detail, errTail = classify(br)
		} else {
			st, detail, errTail = classify(bufio.NewReader(f))
		}
	} else {
		st, detail, errTail = classify(bufio.NewReader(f))
	}
	if st == "idle" && errTail && errorUnsettledPath(path) {
		return "working", ""
	}
	return st, detail
}

// errSettle is how long events.jsonl must stay unchanged after a failure-grade session.error
// before that error is taken as the turn's final outcome. The CLI can write a session.error and
// then recover (a retry) by appending assistant output; a poll that read the error as the end
// would notify and consume the report arm for a turn that goes on, and the real turn_end would
// then not notify. Nothing the CLI writes promises that no recovery follows, so the file going
// quiet is the evidence. A failed turn costs this much latency; a variable so tests can set it.
var errSettle = 5 * time.Second

// classifyDetail classifies the state and adds what an outstanding permission was asking for
// (for the docs/log/75 P5 carry-over). detail is filled only while waiting on a permission, and
// stays empty when it cannot be read.
func classifyDetail(r io.Reader) (string, string) {
	st, detail, _ := classify(r)
	return st, detail
}

// classify is classifyDetail that also says whether the turn was closed by a trailing
// failure-grade session.error rather than a turn_end (the verdict the caller may hold back until
// the error has settled).
func classify(r io.Reader) (string, string, bool) {
	open := false                 // after user.message / turn_start, before turn_end
	errored := false              // closed by a session.error, not by a turn_end
	perms := map[string]bool{}    // requestIds requested and not yet completed
	detail := map[string]string{} // requestId -> what it asked for (only where readable)
	last := ""                    // the last requested id (this is the one displayed)
	subs := map[string]bool{}     // subagents with a turn in progress
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	for sc.Scan() {
		var ev struct {
			Type    string `json:"type"`
			AgentID string `json:"agentId"`
			Data    struct {
				RequestID string `json:"requestId"`
				// The subject of the permission. The events.jsonl schema moves between
				// versions, so this is used only when it happens to be there: deciding
				// that a permission is pending needs nothing but the requestId. When it
				// is empty the carry-over card states the fact alone.
				ToolName string `json:"toolName"`
				Tool     string `json:"tool"`
				Command  string `json:"command"`
				Title    string `json:"title"`
				Message  string `json:"message"`
			} `json:"data"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		// A permission a subagent asks for blocks the member all the same.
		if ev.AgentID != "" && ev.Type != "permission.requested" && ev.Type != "permission.completed" {
			switch ev.Type {
			case "assistant.turn_start", "assistant.message", "tool.execution_start":
				subs[ev.AgentID] = true // the last two: output after an error is a retry
			case "session.error":
				// Like the parent's, a turn that died with an error writes no turn_end.
				if isTurnError(ev.Data.Message) {
					delete(subs, ev.AgentID)
				}
			case "assistant.turn_end", "subagent.completed", "subagent.failed", "abort":
				delete(subs, ev.AgentID)
			}
			continue
		}
		switch ev.Type {
		case "user.message", "assistant.turn_start":
			open = true
			// A subagent that stopped without a closing event must not outlive the next
			// prompt; one still running re-enters with its next turn_start.
			if ev.Type == "user.message" {
				clear(subs)
			}
		case "assistant.message", "tool.execution_start":
			// Output after a session.error means the turn went on (a retry): working again.
			// Before any error this changes nothing, the turn is already open.
			if errored {
				open = true
				errored = false
			}
		case "assistant.turn_end":
			open = false
			errored = false
		case "session.error":
			// A turn that died with an error writes no turn_end (recorded: session.error is the
			// last line), so without this it reads working forever. The model-fallback notice
			// is not a failure: the turn runs on.
			if isTurnError(ev.Data.Message) {
				open = false
				errored = true
				clear(subs)
			}
		case "permission.requested":
			if ev.Data.RequestID != "" {
				perms[ev.Data.RequestID] = true
				last = ev.Data.RequestID
				if d := firstNonEmpty(ev.Data.Title, ev.Data.Command, ev.Data.ToolName, ev.Data.Tool); d != "" {
					detail[ev.Data.RequestID] = d
				}
			}
		case "permission.completed":
			delete(perms, ev.Data.RequestID)
		case "session.shutdown":
			// A graceful shutdown was recorded, so nothing runs after this: any turn or
			// permission still open died with the process.
			open = false
			perms = map[string]bool{}
			clear(subs)
		case "session.start", "session.resume", "abort":
			// A new process or a cancelled turn runs no subagent from before.
			clear(subs)
		}
	}
	if len(perms) > 0 {
		if perms[last] {
			return "question", detail[last], false
		}
		for id := range perms {
			return "question", detail[id], false
		}
		return "question", "", false
	}
	if open || len(subs) > 0 {
		return "working", "", false
	}
	return "idle", "", errored
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// TurnMark is the turn identity's start half (agents.LiveStateTraits.TurnMark): events.jsonl's
// size, which only grows. Terminal route only; the managed driver reports its own end.
func TurnMark(m session.Meta) (string, bool) {
	if m.DriverKind() == session.DriverManaged {
		return "", false
	}
	sid := SessionID(m)
	if sid == "" {
		return "", false
	}
	return agents.FileSizeMark(EventsPath(sid))
}

// EndedAfter reports whether the new input reached events.jsonl after mark (user.message) and a closing event (assistant.turn_end, or the session.shutdown
// classifyDetail also reads as closed) followed it. The previous
// turn's idle ends before the mark, so it never counts as the new turn's end.
func EndedAfter(m session.Meta, mark string) (after, known bool) {
	sid := SessionID(m)
	if sid == "" {
		return false, false
	}
	end := turnEnd
	if p := EventsPath(sid); errorUnsettledPath(p) {
		end = typeIs("assistant.turn_end", "session.shutdown") // see errSettle
	}
	return agents.EndedAfterOffset(EventsPath(sid), mark, tailWindow,
		typeIs("user.message"), end)
}

// InputSeen reports whether the new input's user.message reached events.jsonl at or after mark
// (agents.LiveStateTraits.InputSeen).
func InputSeen(m session.Meta, mark string) (seen, known bool) {
	sid := SessionID(m)
	if sid == "" {
		return false, false
	}
	return agents.InputSeenOffset(EventsPath(sid), mark, typeIs("user.message"))
}

// typeIs matches a line of the session's own agent by type; a subagent's never matches, so its
// prompt is not the member's input arriving and its turn_end does not end the turn.
func typeIs(types ...string) func([]byte) bool {
	return func(line []byte) bool {
		var ev struct {
			Type    string `json:"type"`
			AgentID string `json:"agentId"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.AgentID != "" {
			return false
		}
		for _, t := range types {
			if ev.Type == t {
				return true
			}
		}
		return false
	}
}

// turnEnd is a line that closes a turn: assistant.turn_end, session.shutdown, or a session.error
// that is a failure (classifyDetail reads all three as closed).
func turnEnd(line []byte) bool {
	if typeIs("assistant.turn_end", "session.shutdown")(line) {
		return true
	}
	var ev struct {
		Type string `json:"type"`
		Data struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	return json.Unmarshal(line, &ev) == nil && ev.Type == "session.error" && isTurnError(ev.Data.Message) &&
		!isSubagentLine(line)
}

// errorUnsettledPath reports whether the file was written to within errSettle (an unreadable
// mtime counts as settled: "when in doubt" must not leave a dead turn working forever).
func errorUnsettledPath(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && time.Since(fi.ModTime()) < errSettle
}
