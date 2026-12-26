package cursor

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// PromptMark is agents.LiveStateTraits.InitialPromptMark: the chat id and how many user rows its
// transcript holds before the keys go in. It counts rows, never bytes: cursor drops the previous
// turn's turn_ended line when the next turn begins (measured on 2026.12.15), so the new user row
// starts before where the file ended. A row's <timestamp> is a sentence to the minute, so the
// position is what tells this prompt from an older one of the same text. ok=false before there is
// a chat id, for a transcript that cannot be read or is caught mid-write, and for Managed, which
// writes none.
func PromptMark(m session.Meta) (string, bool) {
	chatID, s, _, ok := rowMark(m)
	if !ok {
		return "", false
	}
	return chatID + "/" + strconv.Itoa(len(s.users)), true
}

// rowMark is the transcript a mark is taken on; fi is nil before it is written. A count taken
// mid-write would leave an older row past the mark, so a write in progress is waited out, and an
// empty file (truncated for a rewrite; one not written yet does not exist) or an unfinished last
// line that stays gives none.
func rowMark(m session.Meta) (chatID string, s rowSummary, fi os.FileInfo, ok bool) {
	if m.DriverKind() == session.DriverManaged {
		return "", rowSummary{}, nil, false
	}
	chatID = ChatID(m)
	if chatID == "" {
		return "", rowSummary{}, nil, false
	}
	s, fi, ok = summarizeForMark(transcriptPath(m.Dir, chatID))
	if !ok {
		return "", rowSummary{}, nil, false
	}
	return chatID, s, fi, true
}

// PromptSeenSince is agents.LiveStateTraits.InitialPromptSeen: whether the transcript holds, past
// mark's rows, a user row whose <user_query> is exactly prompt. since is not read.
//
// Measured on 2026.12.15: the row is written once the server takes the turn (3-5 s after the
// Enter, before any tool runs) and holds a long paste in full, though the composer shows it as
// "[Pasted text #1 +N lines]". A turn the server never took writes only turn_ended with status
// error, so a refused prompt does not read as seen.
//
// known=false without a mark for this chat (without one an older row of the same text could pass
// for this prompt), when the transcript cannot be read, and for Managed.
func PromptSeenSince(m session.Meta, _ time.Time, mark, prompt string) (seen, known bool) {
	want := agents.ComparableTypedText(prompt)
	if m.DriverKind() == session.DriverManaged || want == "" {
		return false, false
	}
	chatID := ChatID(m)
	before, ok := markedRows(mark, chatID)
	if !ok {
		return false, false
	}
	read := eachUserRow(transcriptPath(m.Dir, chatID), func(i int, row line) bool {
		seen = i >= before && agents.ComparableTypedText(userQuery(row)) == want
		return seen
	})
	return seen, seen || read
}

// eachUserRow calls fn with each user row of the transcript and its index among them, until fn
// returns true. It reports whether the file was read that far; a file not written yet holds no
// row. The whole file is read, because the index has to count from its start.
func eachUserRow(path string, fn func(i int, row line) bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return os.IsNotExist(err)
	}
	defer f.Close()
	i := 0
	_, ok := readRows(f, func(data []byte, user, _ bool) bool {
		if !user {
			return false
		}
		var row line
		if json.Unmarshal(data, &row) != nil {
			row = line{} // a content decoded in part must not pass for the prompt
		}
		i++
		return fn(i-1, row)
	})
	return ok
}

// userQuery is the text typed for a user row. The wrapper is cut from the first opening tag to the
// last closing one, so a prompt that itself holds the tags stays whole (cleanUserText, for the
// mirror, stops at the first closing tag).
func userQuery(row line) string {
	var b strings.Builder
	for _, c := range row.Message.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	const open, closing = "<user_query>", "</user_query>"
	text := b.String()
	start, end := strings.Index(text, open), strings.LastIndex(text, closing)
	if start < 0 || end < start+len(open) {
		return text
	}
	return text[start+len(open) : end]
}
