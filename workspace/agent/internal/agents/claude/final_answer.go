package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

var _ agents.FinalAnswerReader = agentImpl{}

// finalAnswerWindow bounds the second look at a turn that is longer than the tail window.
const finalAnswerWindow = 8 << 20

// FinalAnswer reads the end of the newest turn in the transcript: an end_turn carries the text it
// ends on, and the Stop summary after it says that no hook sent the turn on.
func (agentImpl) FinalAnswer(m session.Meta) (agents.FinalAnswer, bool) {
	for _, p := range byMtime(rawJSONLPathsIn(agentImpl{}.Conversation(m), session.CWDForUUID(session.UUID(m.Dir, m.Name)))) {
		ans, ok, found := finalAnswerIn(p)
		if found {
			return ans, ok
		}
	}
	return agents.FinalAnswer{}, false
}

// Conversation is the id claude writes under. Unlike LiveSID there is no way back to the slot's own
// id: once claude moved on, that log is of an earlier conversation.
func (agentImpl) Conversation(m session.Meta) string {
	slot := session.UUID(m.Dir, m.Name)
	if live := sids.Read(slot); live != "" {
		return live
	}
	return slot
}

// finalAnswerIn answers from one log; found=false when it was read whole and is a stub.
func finalAnswerIn(p string) (ans agents.FinalAnswer, ok, found bool) {
	for _, w := range []int64{transcriptTailWindow, finalAnswerWindow} {
		lines, truncated, read := lastLines(p, w)
		if !read {
			return agents.FinalAnswer{}, false, true
		}
		ans, v := finalAnswerFrom(lines, truncated)
		switch {
		case v == tailDecides:
			return ans, true, true
		case v == tailBroken:
			return agents.FinalAnswer{}, false, true
		case !truncated:
			return agents.FinalAnswer{}, false, false
		}
	}
	return agents.FinalAnswer{}, false, true
}

func lastLines(p string, w int64) (lines [][]byte, truncated, ok bool) {
	f, err := os.Open(p)
	if err != nil {
		return nil, false, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, false, false
	}
	lines, ok = windowLines(f, fi.Size(), w)
	return lines, fi.Size() > w, ok
}

type tailVerdict int

const (
	tailTooShort tailVerdict = iota // what decides is not in these lines
	tailDecides
	tailBroken // a line that matters cannot be read
)

// finalAnswerFrom decides from the last lines of a log.
func finalAnswerFrom(lines [][]byte, truncated bool) (agents.FinalAnswer, tailVerdict) {
	stopped := false
	for i := len(lines) - 1; i >= 0; i-- {
		if len(bytes.TrimSpace(lines[i])) == 0 {
			continue
		}
		var s stopRecord
		if json.Unmarshal(lines[i], &s) != nil {
			return agents.FinalAnswer{}, tailBroken // half written: it may be the next prompt
		}
		if s.summary() && !s.IsSidechain {
			stopped = true
			continue
		}
		r, real := terminalRecord(lines[i])
		if !real {
			continue
		}
		if first, ok := besideTheTurns(lines, i); ok {
			i = first
			continue
		}
		if r.Type != "assistant" || r.IsAPIError || r.Message.StopReason != "end_turn" ||
			!stopped || turnGoesOnAfter(lines, i) {
			return agents.FinalAnswer{}, tailDecides
		}
		// A turn wrapped up at the usage limit ends like any other, with its work left undone. The
		// note may stand anywhere in the turn.
		switch _, wrapped, _, whole := wrapUpWalk(lines[:i+1]); {
		case wrapped:
			return agents.FinalAnswer{}, tailDecides
		case !whole && truncated:
			return agents.FinalAnswer{}, tailTooShort
		case !whole && !allValid(lines[:i]):
			return agents.FinalAnswer{}, tailBroken
		}
		at, err := time.Parse(time.RFC3339Nano, r.Timestamp)
		if err != nil {
			return agents.FinalAnswer{}, tailBroken
		}
		text := AssistantText(lines[i])
		if strings.TrimSpace(text) == "" {
			return agents.FinalAnswer{}, tailDecides
		}
		return agents.FinalAnswer{Text: text, At: at}, tailDecides
	}
	return agents.FinalAnswer{}, tailTooShort
}

func allValid(lines [][]byte) bool {
	for _, l := range lines {
		if len(bytes.TrimSpace(l)) > 0 && !json.Valid(l) {
			return false
		}
	}
	return true
}

// besideTheTurns reports that the record at i is one claude wrote itself and that starts no turn, and
// where what belongs to it begins: the summary a compaction leaves, or the traces of a command that
// ran locally (/model), which are its name and then its output. Either alone is not enough: the
// name of a prompt command does start a turn, and a prompt can quote an output.
func besideTheTurns(lines [][]byte, i int) (first int, ok bool) {
	var r wrapUpRecord
	if json.Unmarshal(lines[i], &r) != nil || r.Type != "user" {
		return i, false
	}
	text := userText(r.Message)
	switch {
	case r.IsCompactSummary, r.IsMeta && strings.HasPrefix(text, "<local-command-caveat>"):
		return i, true
	case strings.HasPrefix(text, "<local-command-stdout>"), strings.HasPrefix(text, "<local-command-stderr>"):
		for j := i - 1; j >= 0; j-- {
			if _, real := terminalRecord(lines[j]); !real {
				if len(bytes.TrimSpace(lines[j])) > 0 && !json.Valid(lines[j]) {
					return i, false
				}
				continue
			}
			var c wrapUpRecord
			_ = json.Unmarshal(lines[j], &c) // terminalRecord read it
			return j, c.Type == "user" && strings.HasPrefix(userText(c.Message), "<command-name>")
		}
	}
	return i, false
}
