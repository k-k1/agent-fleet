package cursor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// PromptMark is agents.LiveStateTraits.InitialPromptMark: the chat id and how many user rows its
// transcript holds before the keys go in. It counts rows, never bytes: cursor drops the previous
// turn's turn_ended line when the next turn begins (measured on 2026.12.15), so the new user row
// starts before where the file ended. A row's <timestamp> is a sentence to the minute, so the
// position is what tells this prompt from an older one of the same text. ok=false before there is
// a chat id, for an unreadable transcript, and for Managed, which writes none.
func PromptMark(m session.Meta) (string, bool) {
	mark, _, ok := rowMark(m)
	return mark, ok
}

// rowMark is PromptMark plus the transcript's size as it was before the rows were counted.
func rowMark(m session.Meta) (mark string, size int64, ok bool) {
	if m.DriverKind() == session.DriverManaged {
		return "", 0, false
	}
	chatID := ChatID(m)
	if chatID == "" {
		return "", 0, false
	}
	rows, size, ok := countUserRows(transcriptPath(m.Dir, chatID))
	if !ok {
		return "", 0, false
	}
	return chatID + "/" + strconv.Itoa(rows), size, true
}

type rowCount struct {
	rows    int
	size    int64
	modTime time.Time
}

// rowCounts keeps each transcript's count while its size and modification time stay the same.
// The sessions list takes a TurnMark before and after every read of an idle session, and a
// count reads the whole file (measured: about 40 ms for 5 MB).
var rowCounts sync.Map // path -> rowCount

// countUserRows counts the user rows of the transcript at path; a file not written yet has none.
// size is taken before the count, so a write during it shows as a change next time.
func countUserRows(path string) (rows int, size int64, ok bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, os.IsNotExist(err)
	}
	if v, hit := rowCounts.Load(path); hit {
		if c := v.(rowCount); c.size == fi.Size() && c.modTime.Equal(fi.ModTime()) {
			return c.rows, c.size, true
		}
	}
	if !eachUserRow(path, func(int, line) bool { rows++; return false }) {
		return 0, 0, false
	}
	rowCounts.Store(path, rowCount{rows: rows, size: fi.Size(), modTime: fi.ModTime()})
	return rows, fi.Size(), true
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

// markedRows is the user-row count of a PromptMark or a TurnMark, ok=false unless it was taken
// on chatID.
func markedRows(mark, chatID string) (int, bool) {
	markedChat, rest, _ := strings.Cut(mark, "/")
	count, _, _ := strings.Cut(rest, "/")
	rows, err := strconv.Atoi(count)
	return rows, chatID != "" && markedChat == chatID && err == nil && rows >= 0
}

// eachUserRow calls fn with each user row of the transcript and its index among them, until fn
// returns true. It reports what eachRow reports.
func eachUserRow(path string, fn func(i int, row line) bool) bool {
	i := 0
	return eachRow(path, func(row line) bool {
		if row.Role != "user" {
			return false
		}
		i++
		return fn(i-1, row)
	})
}

// eachRow calls fn with each user and turn_ended row of the transcript until fn returns true.
// It reports whether the file was read that far; a file not written yet holds no row. The whole
// file is read, because user rows have to be counted from its start.
func eachRow(path string, fn func(row line) bool) bool {
	f, err := os.Open(path)
	if err != nil {
		return os.IsNotExist(err)
	}
	defer f.Close()
	br := bufio.NewReader(f)
	for {
		data, err := br.ReadBytes('\n')
		var row line
		// The cheap filter spares the decode of the assistant rows.
		if (bytes.Contains(data, []byte(`"user"`)) || bytes.Contains(data, []byte(`"turn_ended"`))) &&
			json.Unmarshal(data, &row) == nil && (row.Role == "user" || row.Type == "turn_ended") {
			if fn(row) {
				return true
			}
		}
		if err != nil {
			return err == io.EOF
		}
	}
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
