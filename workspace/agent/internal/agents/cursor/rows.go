package cursor

// Counting a Terminal transcript's rows for the turn marks. A mark locates an input by how many
// user rows precede it, so every read has to count from the start of the file, and the sessions
// list reads on every poll: the counts are kept while the file stays as it was.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
)

// rowSummary is what the turn reads need from a transcript.
type rowSummary struct {
	users [][8]byte // for each user row, a fingerprint of it and the user rows ahead of it
	ended int       // user rows ahead of the last turn_ended row, 0 without one
	torn  bool      // the last line is not finished, so a row may be missing from users
}

// anchor is the fingerprint of the first n user rows, "" for n = 0. A mark keeps it because the
// same count is no proof of the same history: a transcript rewritten from other messages would
// put an older row past the mark.
func (s rowSummary) anchor(n int) string {
	if n == 0 {
		return ""
	}
	return hex.EncodeToString(s.users[n-1][:])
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
// under may have seen only part of it: it is taken once more, and a second change answers
// ok=false rather than a count that may be short.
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
		s, before, after, ok := scanFile(path)
		if !ok {
			break
		}
		if sameWrite(before, after) {
			scans.Store(path, scannedRows{fi: before, rowSummary: s})
			return s, before, true
		}
	}
	return rowSummary{}, nil, false
}

// sameWrite reports whether two stats show the same file with nothing written in between.
func sameWrite(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// scanFile counts path; before is the file as opened, after is what path names once it is read.
func scanFile(path string) (s rowSummary, before, after os.FileInfo, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return s, nil, nil, false
	}
	defer f.Close()
	if before, err = f.Stat(); err != nil {
		return s, nil, nil, false
	}
	torn, read := readRows(f, func(data []byte, user, ended bool) bool {
		if ended {
			s.ended = len(s.users)
		}
		if user {
			var prev [8]byte
			if n := len(s.users); n > 0 {
				prev = s.users[n-1]
			}
			sum := sha256.Sum256(append(prev[:], bytes.TrimRight(data, "\n")...))
			s.users = append(s.users, [8]byte(sum[:8]))
		}
		return false
	})
	s.torn = torn
	scanDone()
	after, err = os.Stat(path)
	return s, before, after, read && err == nil
}

// readRows calls fn with each user and turn_ended row of r until fn returns true. ok reports
// whether r was read that far, torn that its last line is not finished JSON. Only the two fields
// that tell the rows apart are decoded, so a row whose content changed shape is still counted.
func readRows(r io.Reader, fn func(data []byte, user, ended bool) bool) (torn, ok bool) {
	br := bufio.NewReader(r)
	for {
		data, err := br.ReadBytes('\n')
		// The cheap filter spares the decode of the assistant rows.
		if bytes.Contains(data, []byte(`"user"`)) || bytes.Contains(data, []byte(`"turn_ended"`)) {
			var row struct {
				Role string `json:"role"`
				Type string `json:"type"`
			}
			if json.Unmarshal(data, &row) == nil {
				user, ended := row.Role == "user", row.Type == "turn_ended"
				if (user || ended) && fn(data, user, ended) {
					return false, true
				}
			}
		}
		if err != nil {
			return len(data) > 0 && !json.Valid(data), err == io.EOF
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
