package cursor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// markedChat gives a Terminal slot with a chat id and a writer for its transcript.
func markedChat(t *testing.T, name, chat string) (session.Meta, func(rows ...string)) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCursor}
	sids.Write(session.UUID(m.Dir, m.Name), chat)
	p := transcriptPath(m.Dir, chat)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	return m, func(rows ...string) {
		t.Helper()
		body := ""
		for _, r := range rows {
			body += r
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func turnMark(t *testing.T, m session.Meta) string {
	t.Helper()
	mark, ok := TurnMark(m)
	if !ok {
		t.Fatal("no mark")
	}
	return mark
}

func checkTurn(t *testing.T, label string, m session.Meta, mark string, seen, ended, known bool) {
	t.Helper()
	if s, k := InputSeen(m, mark); s != seen || k != known {
		t.Errorf("%s: InputSeen = %v %v, want %v %v", label, s, k, seen, known)
	}
	if a, k := EndedAfter(m, mark); a != ended || k != known {
		t.Errorf("%s: EndedAfter = %v %v, want %v %v", label, a, k, ended, known)
	}
}

// The file states of a chat's later turns as cursor 2026.12.15 writes them: the next turn drops
// the previous turn_ended line, so its user row starts before where the file ended at the mark.
func TestTurnMarkAcrossTurns(t *testing.T) {
	m, write := markedChat(t, "cu-mark", "11111111-1111-4111-8111-111111111112")

	// Before the first turn there is no file.
	fresh := turnMark(t, m)
	checkTurn(t, "no file", m, fresh, false, false, true)
	write(promptRow("one"))
	checkTurn(t, "the first turn runs", m, fresh, true, false, true)
	write(promptRow("one"), answerRow, endedRow)
	checkTurn(t, "the first turn ended", m, fresh, true, true, true)

	second := turnMark(t, m)
	checkTurn(t, "the previous turn", m, second, false, false, true)
	write(promptRow("one"), answerRow, endedRow, endedRow)
	checkTurn(t, "a late previous end", m, second, false, false, true)
	write(promptRow("one"), answerRow, refusedRow)
	checkTurn(t, "a refused turn", m, second, false, false, true)
	write(promptRow("one"), answerRow, promptRow("two"))
	checkTurn(t, "the second turn runs", m, second, true, false, true)
	write(promptRow("one"), answerRow, promptRow("two"), answerRow, endedRow)
	checkTurn(t, "the second turn ended", m, second, true, true, true)

	// An input typed while a turn runs: that turn's own end is not the new input's.
	write(promptRow("one"), answerRow, promptRow("two"))
	during := turnMark(t, m)
	write(promptRow("one"), answerRow, promptRow("two"), answerRow, endedRow)
	checkTurn(t, "the running turn's end", m, during, false, false, true)
}

// A mark that no longer describes the transcript judges nothing.
func TestTurnMarkUnknown(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111113"
	m, write := markedChat(t, "cu-unknown", chat)
	write(promptRow("one"), answerRow, promptRow("two"), answerRow, endedRow)
	mark := turnMark(t, m)
	write(promptRow("two"), answerRow, endedRow)
	checkTurn(t, "fewer user rows than marked", m, mark, false, false, false)
	if err := os.Remove(transcriptPath(m.Dir, chat)); err != nil {
		t.Fatal(err)
	}
	checkTurn(t, "the file gone", m, mark, false, false, false)
	write(promptRow("two"), answerRow, endedRow)
	checkTurn(t, "another chat's mark", m, "11111111-1111-4111-8111-111111111199/0/0", false, false, false)
	// The mark an Agent before this one stored: a byte offset and a prefix fingerprint.
	checkTurn(t, "a byte-offset mark", m, "931:256:0123456789abcdef", false, false, false)

	p := transcriptPath(m.Dir, chat)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	checkTurn(t, "unreadable", m, chat+"/0/0", false, false, false)
	if got, ok := TurnMark(m); ok {
		t.Errorf("an unreadable transcript has mark %q", got)
	}

	managed := m
	managed.Driver = session.DriverManaged
	if got, ok := TurnMark(managed); ok {
		t.Errorf("managed has mark %q", got)
	}
}

// sessionx compares two marks to tell whether the transcript moved while it was read, so a write
// that adds no user row changes the mark too.
func TestTurnMarkMovesWithEveryWrite(t *testing.T) {
	m, write := markedChat(t, "cu-moves", "11111111-1111-4111-8111-111111111115")
	write(promptRow("one"))
	before := turnMark(t, m)
	write(promptRow("one"), answerRow)
	if after := turnMark(t, m); after == before {
		t.Errorf("an assistant row left the mark at %q", after)
	}
}

// rewrite replaces the transcript's bytes and puts its modification time back to at.
func rewrite(t *testing.T, path, body string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// A count is kept while the file is the same one with the same size and modification time, and
// only then. other has one's length and no user row.
func TestTurnReadsKeepTheCount(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111116"
	m, write := markedChat(t, "cu-cache", chat)
	p := transcriptPath(m.Dir, chat)
	one := promptRow("one")
	other := strings.Repeat(" ", len(one)-1) + "\n"
	at := time.Unix(1_800_000_000, 0)
	rows := func(label string, want int) string {
		t.Helper()
		mark := turnMark(t, m)
		if got, ok := markedRows(mark, chat); !ok || got != want {
			t.Errorf("%s: mark %q counts %d user rows, want %d", label, mark, got, want)
		}
		return mark
	}

	write(one)
	rewrite(t, p, one, at)
	before := rows("first read", 1)
	rewrite(t, p, other, at)
	if got := rows("nothing to tell the files apart", 1); got != before {
		t.Errorf("the token changed: %q then %q", before, got)
	}
	rewrite(t, p, other, at.Add(time.Second))
	if got := rows("another modification time", 0); got == before {
		t.Errorf("a same-size write left the token at %q", got)
	}

	rewrite(t, p, one, at)
	rows("back at the first time", 1)
	rewrite(t, p, one+one, at)
	rows("another size at the first time", 2)

	// The same size and time, but another file.
	rewrite(t, p, one, at)
	rows("rewritten", 1)
	next := p + ".next"
	rewrite(t, next, other, at)
	if err := os.Rename(next, p); err != nil {
		t.Fatal(err)
	}
	rows("replaced", 0)
}

// cursor rewrites the file in place, so a count can see half of it: one the file changed under
// is taken again.
func TestTurnReadsRecountAChangingFile(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111117"
	m, write := markedChat(t, "cu-moving", chat)
	p := transcriptPath(m.Dir, chat)
	prev := scanDone
	t.Cleanup(func() { scanDone = prev })

	write(promptRow("one"))
	counts := 0
	scanDone = func() {
		if counts++; counts == 1 {
			write(promptRow("one"), answerRow, promptRow("two"))
		}
	}
	if s, _, ok := summarize(p); !ok || s.users != 2 || counts != 2 {
		t.Errorf("users=%d ok=%v after %d counts, want 2 after 2", s.users, ok, counts)
	}

	// A file that never holds still is answered, and counted again next time.
	body := promptRow("one")
	counts = 0
	scanDone = func() {
		counts++
		body += answerRow
		write(body)
	}
	write(body)
	if s, _, ok := summarize(p); !ok || s.users != 1 || counts != 2 {
		t.Errorf("users=%d ok=%v after %d counts, want 1 after 2", s.users, ok, counts)
	}
	scanDone = func() { counts++ }
	summarize(p)
	if counts != 3 {
		t.Errorf("a count of a changing file was kept (%d counts)", counts)
	}
	checkTurn(t, "settled", m, chat+"/0/0", true, false, true)
}
