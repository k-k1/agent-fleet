package cursor

// Classifying live state (working / idle) from the tail of the JSONL transcript. cursor's
// TUI/-p route writes a row for the user prompt, streams the response and tool rows, and
// finally records turn_ended (measured; the next turn drops that line again, 2026.12.15), so "is a turn still open" decides it (the same shape
// as the copilot events.jsonl classification, and independent of TUI strings, which matches
// the false-idle lesson). The managed (ACP) route writes no transcript, so its state comes
// from the driver's runTurn boundaries (Track A2).
//
// The TUI's modals — a command approval and a plan launch's build approval — leave no trace
// in the JSONL while they wait: the turn simply stays open. So an open turn is checked
// against the pane (modal.go), and one held by a modal reads "permission" or "plan" rather
// than "working", the same answer the free-text gate gets.

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// tailWindow bounds how much of the JSONL the poll reads. 128KB covers several turns, which
// is enough: any older open marker is necessarily closed by a turn_ended within the window.
const tailWindow = 128 * 1024

// LiveState classifies the session's live state ("" when unknowable — no chat id allocated
// yet, or no transcript file yet, i.e. right after launch).
func LiveState(m session.Meta) string {
	// managed (ACP) writes no transcript, so the JSONL classification below always comes back
	// empty. Without feeding it from the turn state machine, neither the list chip nor the
	// reaper's classification is set (driver.go managedLiveState).
	if m.DriverKind() == session.DriverManaged {
		return managedLiveState(m)
	}
	chatID := ChatID(m)
	if chatID == "" {
		return ""
	}
	path := transcriptPath(m.Dir, chatID)
	st := liveStateFromFile(path)
	if st == "working" {
		// Only an open turn can be waiting on a modal, so an idle poll never pays for the capture.
		if modal := TerminalModal(m); modal != "" {
			return modal
		}
	}
	return st
}

func liveStateFromFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "" // not created yet — unknown (the caller treats it as no state)
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > tailWindow {
		if _, err := f.Seek(st.Size()-tailWindow, io.SeekStart); err == nil {
			br := bufio.NewReader(f)
			_, _ = br.ReadString('\n') // discard the partial line the mid-file start produced
			return classify(br)
		}
	}
	return classify(bufio.NewReader(f))
}

func classify(r io.Reader) string {
	open := false // after a role row, before turn_ended
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 256*1024), 8*1024*1024)
	for sc.Scan() {
		var ev struct {
			Role string `json:"role"`
			Type string `json:"type"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch {
		case ev.Type == "turn_ended":
			open = false
		case ev.Role == "user" || ev.Role == "assistant":
			open = true
		}
	}
	if open {
		return "working"
	}
	return "idle"
}

// TurnMark is the turn identity's start half (agents.LiveStateTraits.TurnMark): "chat
// id/user rows/those rows' fingerprint/size-mtime". The new input is located by rows, not
// bytes: cursor drops the previous turn's turn_ended line when the next turn begins (measured on
// 2026.12.15), so the new user row starts before where the file ended. EndedAfter and InputSeen
// do not read the last part. It makes the token change on every write, which tells sessionx
// whether the transcript moved while the sessions list was reading it. Terminal route only; the
// managed driver reports its own end.
func TurnMark(m session.Meta) (string, bool) {
	return turnToken(rowMark(m, summarizeForMark))
}

// pollMark is agents.LiveStateTraits.PollMark: TurnMark's token without the wait, for a caller
// that only compares two of them.
func pollMark(m session.Meta) (string, bool) {
	return turnToken(rowMark(m, wholeSummary))
}

func turnToken(chatID string, s rowSummary, fi os.FileInfo, ok bool) (string, bool) {
	if !ok {
		return "", false
	}
	version := "0-0"
	if fi != nil {
		version = strconv.FormatInt(fi.Size(), 10) + "-" + strconv.FormatInt(fi.ModTime().UnixNano(), 10)
	}
	rows := len(s.users)
	return chatID + "/" + strconv.Itoa(rows) + "/" + s.anchor(rows) + "/" + version, true
}

// EndedAfter reports whether a user row (the new input) reached the transcript after mark and a
// turn_ended row followed it.
func EndedAfter(m session.Meta, mark string) (after, known bool) {
	s, before, ok := turnSince(m, mark)
	return ok && s.ended > before, ok
}

// InputSeen reports whether a user row reached the transcript after mark
// (agents.LiveStateTraits.InputSeen).
func InputSeen(m session.Meta, mark string) (seen, known bool) {
	s, before, ok := turnSince(m, mark)
	return ok && len(s.users) > before, ok
}

// turnSince reads the transcript and the user rows mark counted. ok=false when the transcript
// cannot answer: the mark is another chat's, the file is unreadable, or the rows the mark
// counted are not there any more (rewritten, so positions from before mean nothing).
func turnSince(m session.Meta, mark string) (s rowSummary, before int, ok bool) {
	chatID := ChatID(m)
	before, ok = markedRows(mark, chatID)
	parts := strings.Split(mark, "/")
	if !ok || len(parts) != 4 {
		return rowSummary{}, 0, false
	}
	s, _, ok = summarize(transcriptPath(m.Dir, chatID))
	return s, before, ok && len(s.users) >= before && s.anchor(before) == parts[2]
}
