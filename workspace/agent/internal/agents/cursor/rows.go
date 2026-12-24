package cursor

// Counting a Terminal transcript's rows for the turn marks. A mark locates an input by how many
// user rows precede it, so every read has to count from the start of the file, and the sessions
// list reads on every poll: the counts are kept while the file stays as it was.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
)

// rowSummary is what the turn reads need from a transcript.
type rowSummary struct {
	users int // user rows
	ended int // user rows ahead of the last turn_ended row, 0 without one
}

type scannedRows struct {
	fi os.FileInfo // the file as it was when counted
	rowSummary
}

// scans keeps each transcript's last count (path -> scannedRows). Measured: a count of 5 MB
// takes about 40 ms.
var scans sync.Map

// scanDone runs between a count and the check that the file held still (a test seam).
var scanDone = func() {}

// summarize counts the transcript at path; fi is nil for a file not written yet, which holds no
// row. cursor rewrites the file in place at the start of a turn, so a count the file changed
// under may have seen only part of it: it is taken once more and never kept. A second change
// keeps the later count, since a turn's own appends move the file without removing rows.
func summarize(path string) (s rowSummary, fi os.FileInfo, ok bool) {
	fi, err := os.Stat(path)
	if err != nil {
		scans.Delete(path)
		return rowSummary{}, nil, os.IsNotExist(err)
	}
	if v, hit := scans.Load(path); hit {
		if c := v.(scannedRows); sameWrite(c.fi, fi) {
			return c.rowSummary, c.fi, true
		}
	}
	for range 2 {
		var after os.FileInfo
		if s, fi, after, ok = scanFile(path); !ok {
			return rowSummary{}, nil, false
		}
		if sameWrite(fi, after) {
			scans.Store(path, scannedRows{fi: fi, rowSummary: s})
			break
		}
	}
	return s, fi, true
}

// sameWrite reports whether two stats show the same file with nothing written in between.
func sameWrite(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func scanFile(path string) (s rowSummary, before, after os.FileInfo, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return s, nil, nil, false
	}
	defer f.Close()
	if before, err = f.Stat(); err != nil {
		return s, nil, nil, false
	}
	read := readRows(f, func(row line) bool {
		if row.Role == "user" {
			s.users++
		} else {
			s.ended = s.users
		}
		return false
	})
	scanDone()
	after, err = f.Stat()
	return s, before, after, read && err == nil
}

// readRows calls fn with each user and turn_ended row of r until fn returns true. It reports
// whether r was read that far.
func readRows(r io.Reader, fn func(row line) bool) bool {
	br := bufio.NewReader(r)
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

// markedRows is the user-row count of a PromptMark or a TurnMark, ok=false unless it was taken
// on chatID.
func markedRows(mark, chatID string) (int, bool) {
	markedChat, rest, _ := strings.Cut(mark, "/")
	count, _, _ := strings.Cut(rest, "/")
	rows, err := strconv.Atoi(count)
	return rows, chatID != "" && markedChat == chatID && err == nil && rows >= 0
}
