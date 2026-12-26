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
	checkTurn(t, "another chat's mark", m, "11111111-1111-4111-8111-111111111199/0//0-0", false, false, false)
	// The mark an Agent before this one stored: a byte offset and a prefix fingerprint.
	checkTurn(t, "a byte-offset mark", m, "931:256:0123456789abcdef", false, false, false)

	p := transcriptPath(m.Dir, chat)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	checkTurn(t, "unreadable", m, chat+"/0//0-0", false, false, false)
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
	at := time.Unix(1_700_000_000, 0)
	counts := 0
	prev := scanDone
	t.Cleanup(func() { scanDone = prev })
	scanDone = func() { counts++ }

	// The four reads of one version of the file share one count.
	write(one)
	shared := turnMark(t, m)
	PromptMark(m)
	InputSeen(m, shared)
	EndedAfter(m, shared)
	if counts != 1 {
		t.Errorf("one version of the file was counted %d times", counts)
	}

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

	// The same length and user rows, another assistant row: only the time tells.
	rewrite(t, p, one+answerRow, at)
	kept := rows("an answer", 1)
	rewrite(t, p, one+strings.Replace(answerRow, "reply OK", "reply no", 1), at.Add(time.Second))
	if got := rows("another answer", 1); got == kept {
		t.Errorf("a same-size write of the same rows left the token at %q", got)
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
	if s, _, ok := summarize(p); !ok || len(s.users) != 2 || counts != 2 {
		t.Errorf("users=%d ok=%v after %d counts, want 2 after 2", len(s.users), ok, counts)
	}

	// A file that changes under both counts is not judged: neither may have seen all of it.
	mark := turnMark(t, m)
	full := promptRow("one") + answerRow
	counts = 0
	scanDone = func() {
		if counts++; counts == 1 {
			write("")
		} else {
			write(full)
		}
	}
	write(full)
	if _, _, ok := summarize(p); ok || counts != 2 {
		t.Errorf("ok=%v after %d counts, want none after 2", ok, counts)
	}
	counts = 0
	write(full)
	checkOnce := func() (bool, bool) { return InputSeen(m, mark) }
	if seen, known := checkOnce(); seen || known {
		t.Errorf("a changing file: seen=%v known=%v, want unknown", seen, known)
	}
}

// A file replaced while it is counted is counted again: the open file is no longer the one the
// path names.
func TestTurnReadsRecountAReplacedFile(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111118"
	m, write := markedChat(t, "cu-swapped", chat)
	p := transcriptPath(m.Dir, chat)
	prev := scanDone
	t.Cleanup(func() { scanDone = prev })
	write(promptRow("one"))
	counts := 0
	scanDone = func() {
		if counts++; counts == 1 {
			next := p + ".next"
			if err := os.WriteFile(next, []byte(promptRow("one")+promptRow("two")), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(next, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	if s, _, ok := summarize(p); !ok || len(s.users) != 2 {
		t.Errorf("users=%d ok=%v, want 2", len(s.users), ok)
	}
}

// The rows a mark counted have to be there still: the same count, or more, of other rows is
// another history, where an old row would pass for the new input.
func TestTurnMarkAnotherHistory(t *testing.T) {
	m, write := markedChat(t, "cu-history", "11111111-1111-4111-8111-111111111119")
	write(promptRow("one"), answerRow, endedRow)
	mark := turnMark(t, m)
	write(promptRow("other"), answerRow, endedRow)
	checkTurn(t, "as many other rows", m, mark, false, false, false)
	write(promptRow("other"), answerRow, promptRow("more"), answerRow, endedRow)
	checkTurn(t, "more other rows", m, mark, false, false, false)

	// The last marked row is still in its place, and one ahead of it is not.
	write(promptRow("one"), answerRow, promptRow("two"), answerRow, endedRow)
	mark = turnMark(t, m)
	write(promptRow("other"), promptRow("two"), promptRow("more"), answerRow, endedRow)
	checkTurn(t, "another row ahead", m, mark, false, false, false)
}

// A count taken mid-write would leave an older row past the mark.
func TestNoMarkMidWrite(t *testing.T) {
	m, write := markedChat(t, "cu-torn", "11111111-1111-4111-8111-111111111120")
	full := promptRow("two")
	for label, body := range map[string][]string{
		"a row half written": {promptRow("one"), answerRow, full[:len(full)/2]},
		"a truncated file":   {""},
	} {
		write(body...)
		if got, ok := TurnMark(m); ok {
			t.Errorf("%s: mark %q", label, got)
		}
		if got, ok := PromptMark(m); ok {
			t.Errorf("%s: prompt mark %q", label, got)
		}
	}
	// A finished last line without its newline is a whole row.
	write(strings.TrimSuffix(full, "\n"))
	if _, ok := TurnMark(m); !ok {
		t.Error("a whole row without a newline gives no mark")
	}
}

// The rows are told apart by role and type alone, whatever the content looks like.
func TestTurnReadsAnyContentShape(t *testing.T) {
	m, write := markedChat(t, "cu-shape", "11111111-1111-4111-8111-111111111121")
	mark := turnMark(t, m)
	write(`{"role":"user","message":{"content":"text"}}`+"\n", endedRow)
	checkTurn(t, "a string content", m, mark, true, true, true)
}

// onMarkWait runs each pause a mark takes, in place of sleeping, and returns how many there were.
func onMarkWait(t *testing.T, during func(pause int)) *int {
	t.Helper()
	prev := markWait
	t.Cleanup(func() { markWait = prev })
	pauses := 0
	markWait = func(d time.Duration) {
		if d != markQuiet {
			t.Errorf("a pause of %v, want %v", d, markQuiet)
		}
		pauses++
		if during != nil {
			during(pauses)
		}
	}
	return &pauses
}

// justWritten writes body with a modification time ahead of the clock, so that no delay between
// the write and the read lets the time pass for quiet.
func justWritten(t *testing.T, path string, rows ...string) {
	t.Helper()
	rewrite(t, path, strings.Join(rows, ""), time.Now().Add(time.Hour))
}

// A rewrite stopped between two rows looks like a whole, shorter history. A mark from it would
// count too few user rows, and an old one would pass for the new input.
func TestMarkWaitsOutARewrite(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111122"
	m, write := markedChat(t, "cu-rewrite", chat)
	p := transcriptPath(m.Dir, chat)
	history := []string{promptRow("one"), answerRow, promptRow("two"), answerRow}
	for label, part := range map[string][]string{
		"stopped after a row": history[:2],
		"inside a row":        {history[0], history[1], history[2][:len(history[2])/2]},
		"just truncated":      {""},
	} {
		for name, mark := range map[string]func(session.Meta) (string, bool){"turn": TurnMark, "prompt": PromptMark} {
			justWritten(t, p, part...)
			pauses := onMarkWait(t, func(pause int) {
				if pause == 1 {
					write(history...)
				}
			})
			got, ok := mark(m)
			if rows, fits := markedRows(got, chat); !ok || !fits || rows != 2 {
				t.Errorf("%s, %s mark: %q ok=%v, want 2 user rows", label, name, got, ok)
			}
			// The finished file ends the wait; the bound is not what does.
			if *pauses == 0 || *pauses >= markReads-1 {
				t.Errorf("%s, %s mark: %d pauses, want 1 or 2", label, name, *pauses)
			}
		}
	}
}

// Only a file written just now can be in the middle of a write.
func TestMarkOfAQuietFileTakesNoPause(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111123"
	m, _ := markedChat(t, "cu-quiet", chat)
	pauses := onMarkWait(t, nil)
	if _, ok := TurnMark(m); !ok || *pauses != 0 {
		t.Errorf("no file: ok=%v after %d pauses, want a mark at once", ok, *pauses)
	}
	rewrite(t, transcriptPath(m.Dir, chat), promptRow("one"), time.Now().Add(-time.Second))
	if _, ok := TurnMark(m); !ok || *pauses != 0 {
		t.Errorf("a quiet file: ok=%v after %d pauses, want a mark at once", ok, *pauses)
	}
}

// A file one pause leaves as it was is not being written: it is judged then, whole or not.
func TestMarkOfAStillFileTakesOnePause(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111126"
	m, write := markedChat(t, "cu-still", chat)
	p := transcriptPath(m.Dir, chat)
	full := promptRow("two")
	past := time.Now().Add(-time.Minute)
	for label, c := range map[string]struct {
		put  func()
		mark bool
	}{
		"a time ahead of the clock": {func() { justWritten(t, p, full) }, true},
		"an unfinished row left":    {func() { rewrite(t, p, full[:len(full)/2], past) }, false},
		"an empty file left":        {func() { rewrite(t, p, "", past) }, false},
		"an unreadable file": {func() {
			write()
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		c.put()
		pauses := onMarkWait(t, nil)
		if got, ok := TurnMark(m); ok != c.mark || *pauses != 1 {
			t.Errorf("%s: mark %q ok=%v after %d pauses, want ok=%v after 1", label, got, ok, *pauses, c.mark)
		}
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
}

// The pauses are bounded for a file that keeps moving: one unfinished or changing to the end gives
// no mark, and one appended to all along gives one, since what the last read saw is whole.
func TestMarkPausesAreBounded(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111124"
	m, _ := markedChat(t, "cu-bounded", chat)
	p := transcriptPath(m.Dir, chat)
	full := promptRow("two")

	part := []string{promptRow("one"), full[:4]}
	justWritten(t, p, part...)
	pauses := onMarkWait(t, func(int) {
		part = append(part, "x")
		justWritten(t, p, part...)
	})
	if got, ok := TurnMark(m); ok || *pauses != markReads-1 {
		t.Errorf("a growing unfinished row: mark %q ok=%v after %d pauses, want none after %d", got, ok, *pauses, markReads-1)
	}

	rows := []string{promptRow("one")}
	justWritten(t, p, rows...)
	pauses = onMarkWait(t, func(int) {
		rows = append(rows, answerRow)
		justWritten(t, p, rows...)
	})
	got, ok := TurnMark(m)
	if n, fits := markedRows(got, chat); !ok || !fits || n != 1 || *pauses != markReads-1 {
		t.Errorf("an appending turn: mark %q ok=%v after %d pauses, want 1 user row after %d", got, ok, *pauses, markReads-1)
	}

	// Written under every count.
	prev := scanDone
	t.Cleanup(func() { scanDone = prev })
	scanDone = func() {
		rows = append(rows, answerRow)
		justWritten(t, p, rows...)
	}
	rows = append(rows, answerRow)
	justWritten(t, p, rows...)
	pauses = onMarkWait(t, nil)
	if got, ok := TurnMark(m); ok || *pauses != markReads-1 {
		t.Errorf("a file changing under each count: mark %q ok=%v after %d pauses, want none after %d", got, ok, *pauses, markReads-1)
	}
}

// The sessions list compares two marks and never waits for either.
func TestPollMarkNeverPauses(t *testing.T) {
	const chat = "11111111-1111-4111-8111-111111111127"
	m, _ := markedChat(t, "cu-poll", chat)
	p := transcriptPath(m.Dir, chat)
	poll := agentImpl{}.LiveStateTraits().PollMark
	pauses := onMarkWait(t, nil)
	full := promptRow("two")
	for label, c := range map[string]struct {
		body string
		ok   bool
	}{"whole": {full, true}, "unfinished": {full[:len(full)/2], false}, "empty": {"", false}} {
		justWritten(t, p, c.body)
		if got, ok := poll(m); ok != c.ok || *pauses != 0 {
			t.Errorf("%s: mark %q ok=%v after %d pauses, want ok=%v at once", label, got, ok, *pauses, c.ok)
		}
	}
	rewrite(t, p, full, time.Now().Add(-time.Minute))
	got, ok := poll(m)
	if want := turnMark(t, m); !ok || got != want {
		t.Errorf("poll mark %q ok=%v, want TurnMark's %q", got, ok, want)
	}
}

// A row counts when a plain JSON decode reads it as a user or turn_ended row, however the word is
// spelled and whatever the other of the two fields holds.
func TestTurnReadsDecodeAsJSONDoes(t *testing.T) {
	for label, rows := range map[string][2]string{
		"escaped words":       {`{"role":"\u0075ser"}`, `{"type":"turn\u005fended"}`},
		"a number in another": {`{"role":"user","type":1}`, `{"type":"turn_ended","role":{}}`},
	} {
		m, write := markedChat(t, "cu-decode", "11111111-1111-4111-8111-111111111125")
		mark := turnMark(t, m)
		write(rows[0]+"\n", rows[1]+"\n")
		checkTurn(t, label, m, mark, true, true, true)
	}
}
