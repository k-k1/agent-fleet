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
	"time"
)

// rowSummary is what the turn reads need from a transcript. Summarizing a conversation drops no
// user row (read from the 2026.12.23 bundle, not measured): a full write puts the archived
// messages ahead of the current ones and leaves the summaries out.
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

// markQuiet is how long the transcript has to have been left alone before a mark trusts its
// count, and markReads how many counts a mark gets for that. cursor writes a rewrite in several
// calls, so a reader between two of them sees part of the history, and a part that ends after a
// row looks whole: a mark from it counts too few rows, and an old row passes for the new input.
const (
	markQuiet = 50 * time.Millisecond
	markReads = 4
)

// markWait is the pause between two of those counts (a test seam).
var markWait = time.Sleep

// wholeSummary is one count for a mark: ok=false for a file empty, unfinished or changing under
// the count. An empty one was truncated for a rewrite, since one not written yet does not exist.
func wholeSummary(path string) (s rowSummary, fi os.FileInfo, ok bool) {
	s, fi, ok = summarize(path)
	return s, fi, ok && !s.torn && (fi == nil || fi.Size() > 0)
}

// summarizeForMark is wholeSummary with a write in progress waited out. A whole file is taken at
// once when its modification time is markQuiet old. Otherwise a pause decides: a file it leaves
// as it was is not being written, whatever that time says, so the last count stands, whole or
// not. A file that moved through every read is taken if whole at the last: a running turn appends
// row after row.
func summarizeForMark(path string) (s rowSummary, fi os.FileInfo, ok bool) {
	var last os.FileInfo // the file after the read before
	for read := 1; ; read++ {
		s, fi, ok = wholeSummary(path)
		if ok && (fi == nil || time.Since(fi.ModTime()) >= markQuiet) {
			return s, fi, ok
		}
		now, err := os.Stat(path)
		still := last != nil && err == nil && sameWrite(last, now)
		if still || read == markReads {
			return s, fi, ok
		}
		last = now
		markWait(markQuiet)
	}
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
// that tell the rows apart are decoded, whatever type they hold, so a row whose content changed
// shape is still counted.
func readRows(r io.Reader, fn func(data []byte, user, ended bool) bool) (torn, ok bool) {
	br := bufio.NewReader(r)
	for {
		data, err := br.ReadBytes('\n')
		// The cheap filter spares the decode of the assistant rows. Either word spelled with escapes
		// holds `\u00`.
		if bytes.Contains(data, []byte(`"user"`)) || bytes.Contains(data, []byte(`"turn_ended"`)) ||
			bytes.Contains(data, []byte(`\u00`)) {
			var row struct {
				Role any `json:"role"`
				Type any `json:"type"`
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
