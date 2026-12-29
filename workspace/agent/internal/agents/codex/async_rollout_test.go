package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Rollout lines in the shapes codex-cli 0.180.0's TUI wrote, ids neutral.
func askLater(at, call string, titles ...string) []byte {
	var qs []map[string]any
	for _, title := range titles {
		qs = append(qs, map[string]any{"title": title, "options": []string{"Letter A", "Letter B"}})
	}
	args, _ := json.Marshal(map[string]any{"questions": qs})
	ln, _ := json.Marshal(map[string]any{"timestamp": at, "type": "response_item", "payload": map[string]any{
		"type": "function_call", "name": askTool, "call_id": call, "arguments": string(args)}})
	return ln
}

func accepted(at, call string) []byte { return callOutput(at, call, `{\"accepted\":true}`) }

func replies(at, call string, index int, answer string) []byte {
	id, _ := json.Marshal([]any{askTool, call, index})
	body, _ := json.Marshal([]askReply{{Answer: answer, Question: "Pick", QuestionItemID: string(id)}})
	text, _ := json.Marshal(replyOpen + "\n" + string(body) + "\n" + replyClose)
	return userSays(at, strings.Trim(string(text), `"`))
}

func turnFailed(at, turn string) []byte {
	return []byte(`{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"task_complete","turn_id":"` + turn + `","error":{"message":"usage limit"}}}`)
}

const askedTS = "2026-12-29T02:25:47.331Z"

func askedLater(titles ...string) [][]byte {
	return [][]byte{
		taskStarted("2026-12-29T02:25:41.600Z", "t1"),
		userSays("2026-12-29T02:25:41.644Z", "ask me"),
		askLater(askedTS, "call_a", titles...),
		accepted("2026-12-29T02:25:47.400Z", "call_a"),
	}
}

func questionParts(turns []transcript.Turn) (out []transcript.Part) {
	for _, tn := range turns {
		for _, p := range tn.Parts {
			if p.Kind == "question" {
				out = append(out, p)
			}
		}
	}
	return out
}

func TestAsyncQuestionIsAQuestionInTheConversation(t *testing.T) {
	const at = "2026-12-29T02:26:00Z"
	turns, _, pending, _ := parseRolloutFull(append(askedLater("Pick a letter"), taskComplete(at, "t1")))
	parts := questionParts(turns)
	if len(parts) != 1 || parts[0].QID != "call_a" || parts[0].Questions[0].Question != "Pick a letter" ||
		len(parts[0].Questions[0].Options) != 2 || parts[0].Questions[0].Options[1].Label != "Letter B" {
		t.Fatalf("question parts = %+v", parts)
	}
	if parts[0].Answer != "" {
		t.Errorf("the tool's acknowledgement reads as the answer %q", parts[0].Answer)
	}
	if len(pending) != 0 {
		t.Errorf("pending = %+v: it would take the turn out from under the cursor", pending)
	}
	// Read between the call and its acknowledgement.
	if turns, _, pending, _ := parseRolloutFull(askedLater("Pick a letter")[:3]); len(pending) != 0 || len(questionParts(turns)) != 1 {
		t.Errorf("before the acknowledgement: pending = %+v, turns = %+v", pending, turns)
	}

	two := askedLater("First", "Second")
	for name, c := range map[string]struct {
		lines [][]byte
		want  string
	}{
		"answered":        {append(askedLater("Pick a letter"), replies(at, "call_a", 0, "Letter B")), "Letter B"},
		"free text":       {append(askedLater("Pick a letter"), userSays(at, "B please")), ""},
		"first of two":    {append(two[:len(two):len(two)], replies(at, "call_a", 0, "Letter B")), ""},
		"second of two":   {append(two[:len(two):len(two)], replies(at, "call_a", 1, "Letter B")), ""},
		"both of two":     {append(two[:len(two):len(two)], replies(at, "call_a", 1, "Letter B"), replies(at, "call_a", 0, "Letter A")), `"First"="Letter A", "Second"="Letter B"`},
		"another call's":  {append(askedLater("Pick a letter"), replies(at, "call_z", 0, "Letter B")), ""},
		"index too large": {append(askedLater("Pick a letter"), replies(at, "call_a", 7, "Letter B")), ""},
	} {
		turns, _, _, _ := parseRolloutFull(c.lines)
		if parts := questionParts(turns); len(parts) != 1 || parts[0].Answer != c.want {
			t.Errorf("%s: parts = %+v, want the answer %q", name, parts, c.want)
		}
	}

	// codex can write injected context and the message into one item.
	wrapped := bytes.Replace(replies(at, "call_a", 0, "Letter B"), []byte(`"text":"`), []byte(`"text":"<environment_context>\n</environment_context>\n`), 1)
	turns, _, _, _ = parseRolloutFull(append(askedLater("Pick a letter"), wrapped))
	if parts := questionParts(turns); len(parts) != 1 || parts[0].Answer != "Letter B" {
		t.Errorf("reply behind injected context: %+v", parts)
	}

	// A refused call put nothing in front of anyone: it stays a tool trace that shows why.
	turns, _, _, _ = parseRolloutFull([][]byte{askLater(askedTS, "call_a", "Pick"), callOutput(at, "call_a", "unsupported call")})
	if len(questionParts(turns)) != 0 || len(turns) != 1 || turns[0].Parts[0].Kind != "tool" || turns[0].Parts[0].Output != "unsupported call" {
		t.Errorf("refused call: %+v", turns)
	}
}

func TestAsyncQuestionStaysOpenUntilItIsAnswered(t *testing.T) {
	const at = "2026-12-29T02:26:00Z"
	for name, c := range map[string]struct {
		titles []string
		more   [][]byte
		open   bool
	}{
		"just asked":            {nil, nil, true},
		"its turn completed":    {nil, [][]byte{taskComplete(at, "t1")}, true},
		"injected context":      {nil, [][]byte{taskComplete(at, "t1"), taskStarted(at, "t2"), userSays(at, "<environment_context>\\n<cwd>/w</cwd>\\n</environment_context>")}, true},
		"answered":              {nil, [][]byte{replies(at, "call_a", 0, "Letter B")}, false},
		"answered in words":     {nil, [][]byte{taskComplete(at, "t1"), taskStarted(at, "t2"), userSays(at, "B please")}, false},
		"another call's answer": {nil, [][]byte{replies(at, "call_z", 0, "Letter B")}, true},
		"one of two answered":   {[]string{"First", "Second"}, [][]byte{replies(at, "call_a", 0, "Letter A")}, true},
		"both of two answered":  {[]string{"First", "Second"}, [][]byte{replies(at, "call_a", 0, "Letter A"), replies(at, "call_a", 1, "Letter B")}, false},
		"one of two, behind injected context": {[]string{"First", "Second"}, [][]byte{bytes.Replace(replies(at, "call_a", 0, "Letter A"),
			[]byte(`"text":"`), []byte(`"text":"<environment_context>\n</environment_context>\n`), 1)}, true},
		"a later turn interrupted": {[]string{"First", "Second"}, [][]byte{taskComplete(at, "t1"), taskStarted(at, "t2"), replies(at, "call_a", 0, "Letter A"), turnAborted(at, "t2")}, true},
		"a later turn failed":      {[]string{"First", "Second"}, [][]byte{taskComplete(at, "t1"), taskStarted(at, "t2"), replies(at, "call_a", 0, "Letter A"), turnFailed(at, "t2")}, true},
		"interrupted":              {nil, [][]byte{turnAborted(at, "t1")}, false},
		"its turn failed":          {nil, [][]byte{turnFailed(at, "t1")}, false},
		"the call was turned down": {nil, [][]byte{callOutput(at, "call_a", "unsupported call")}, false},
	} {
		titles := c.titles
		if titles == nil {
			titles = []string{"Pick a letter"}
		}
		s := askScan{dialogs: map[string]string{}}
		for _, ln := range append(askedLater(titles...), c.more...) {
			s.feed(ln)
		}
		if got := len(s.async) > 0; got != c.open {
			t.Errorf("%s: open = %v, want %v", name, got, c.open)
		}
	}
}

// The badge says "question" while the turn runs on and after it ended, and text stays welcome:
// typing it is how the question is answered. A dialog is the other way round.
func TestTerminalAsyncQuestionIsAStateAndNoGate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "cx-later", Dir: t.TempDir(), Kind: session.KindCodex}
	sid := session.UUID(m.Dir, m.Name)
	id := "01a0ee31-0000-7000-8000-000000000011"
	asked, _ := time.Parse(time.RFC3339Nano, askedTS)
	check := func(name, stored, qid, state, modal string) {
		t.Helper()
		status.Persist(sid, stored)
		if got := PendingQuestionID(m); got != qid {
			t.Errorf("%s: PendingQuestionID = %q, want %q", name, got, qid)
		}
		li := (agentImpl{}).WireLive(m, true)
		if li.State != state {
			t.Errorf("%s: badge = %q, want %q", name, li.State, state)
		}
		// Without it the reaper reads a wait on the member and stops the turn in the middle.
		if want := stored == "working" && modal == ""; li.BackgroundBusy != want {
			t.Errorf("%s: BackgroundBusy = %v, want %v", name, li.BackgroundBusy, want)
		}
		if got := TerminalModal(m); got != modal {
			t.Errorf("%s: TerminalModal = %q, want %q", name, got, modal)
		}
		id, _ := OpenQuestion(m)
		if got, want := id != "", qid != "" && modal == ""; got != want {
			t.Errorf("%s: OpenQuestion = %v, want %v", name, got, want)
		}
	}
	lines := askedLater("Pick a letter")
	writeSlotRollout(t, m, id, lines...)
	fakeTmuxSession(t, asked.Add(-time.Minute))
	check("turn running", "working", "call_a", "question", "")
	done := append(lines[:len(lines):len(lines)], taskComplete("2026-12-29T02:26:00Z", "t1"))
	writeSlotRollout(t, m, id, done...)
	check("turn ended", "idle", "call_a", "question", "")
	writeSlotRollout(t, m, id, append(done[:len(done):len(done)], userSays("2026-12-29T02:27:00Z", "B please"))...)
	check("answered", "idle", "", "idle", "")
	id = "01a0ee31-0000-7000-8000-000000000013" // a rollout is only ever appended to
	writeSlotRollout(t, m, id, append(lines[:len(lines):len(lines)], askUser("2026-12-29T02:25:50Z", "call_q", "Which?"))...)
	check("a dialog on top", "working", "call_q", "question", "question")

	writeSlotRollout(t, m, id, done...)
	fakeTmuxSession(t, asked.Add(time.Minute))
	check("asked by a process that is gone", "idle", "", "idle", "")

	// Managed: the handle alone knows, so the rollout of a session without one says nothing.
	m.Driver = session.DriverManaged
	if got := PendingQuestionID(m); got != "" {
		t.Errorf("managed without a handle: PendingQuestionID = %q", got)
	}
}

// The turn that asked goes on writing, and the question must not scroll out of the probe.
func TestAsyncQuestionOutlivesTheTail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "cx-long", Dir: t.TempDir(), Kind: session.KindCodex}
	id := "01a0ee31-0000-7000-8000-000000000012"
	lines := askedLater("Pick a letter")
	writeSlotRollout(t, m, id, lines...)
	asked, _ := time.Parse(time.RFC3339Nano, askedTS)
	fakeTmuxSession(t, asked.Add(-time.Minute))
	want := func(when, qid string) {
		t.Helper()
		if got := PendingQuestionID(m); got != qid {
			t.Fatalf("%s: PendingQuestionID = %q, want %q", when, got, qid)
		}
	}
	want("asked", "call_a")
	p := rolloutPath(id)
	add := func(b []byte) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	add(append(callOutput("2026-12-29T02:26:00Z", "call_x", strings.Repeat("x", 300<<10)), '\n'))
	want("300 KiB later", "call_a")
	reply := append(replies("2026-12-29T02:27:00Z", "call_a", 0, "Letter B"), '\n')
	add(reply[:40])
	want("half a line written", "call_a")
	add(reply[40:])
	want("answered", "")

	// Another file under the same name, longer than the one read before.
	other := []byte(`{"type":"session_meta","payload":{"id":"other"}}`)
	writeSlotRollout(t, m, id, other, askLater("2026-12-29T02:28:00Z", "call_b", "Pick again"),
		callOutput("2026-12-29T02:28:01Z", "call_x", strings.Repeat("x", 310<<10)))
	want("replaced", "call_b")
}

func TestForkAnswersAnInheritedAsyncQuestion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Dir: t.TempDir(), Name: "fork", Kind: session.KindCodex, Driver: session.DriverManaged}
	end := func(lines [][]byte) int { return len(bytes.Join(lines, []byte("\n"))) + 1 }
	root := append([][]byte{[]byte(`{"type":"session_meta","payload":{"id":"` + historyRoot + `"}}`)},
		taskStarted("", "A"), askLater("", "call_1", "One"), askLater("", "call_2", "Two"), taskComplete("", "A"))
	child := [][]byte{historyHeader(historyChild, historyRoot, len(root), end(root)),
		taskStarted("", "B"), replies("", "call_1", 0, "Letter A"), taskComplete("", "B")}
	writeSlotRollout(t, m, historyRoot, root...)
	writeSlotRollout(t, m, historyChild, child...)
	writeSlotRollout(t, m, historyLeaf, historyHeader(historyLeaf, historyChild, len(root)+len(child), end(child)),
		taskStarted("", "C"), replies("", "call_2", 0, "Letter B"))
	td, _ := readTranscript(m)
	parts := questionParts(td.Turns)
	if len(parts) != 2 || parts[0].Answer != "Letter A" || parts[1].Answer != "Letter B" {
		t.Fatalf("inherited questions = %+v", parts)
	}
}

func TestForkCompletesACallAnsweredOnBothSides(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Dir: t.TempDir(), Name: "fork", Kind: session.KindCodex, Driver: session.DriverManaged}
	end := func(lines [][]byte) int { return len(bytes.Join(lines, []byte("\n"))) + 1 }
	root := append([][]byte{[]byte(`{"type":"session_meta","payload":{"id":"` + historyRoot + `"}}`)},
		taskStarted("", "A"), askLater("", "call_1", "One", "Two", "Three"), replies("", "call_1", 0, "Letter A"), taskComplete("", "A"))
	child := [][]byte{historyHeader(historyChild, historyRoot, len(root), end(root)),
		taskStarted("", "B"), replies("", "call_1", 1, "Letter B"), taskComplete("", "B")}
	writeSlotRollout(t, m, historyRoot, root...)
	writeSlotRollout(t, m, historyChild, child...)
	writeSlotRollout(t, m, historyLeaf, historyHeader(historyLeaf, historyChild, len(root)+len(child), end(child)),
		taskStarted("", "C"), replies("", "call_1", 2, "Letter A"))
	td, _ := readTranscript(m)
	parts := questionParts(td.Turns)
	if want := `"One"="Letter A", "Two"="Letter B", "Three"="Letter A"`; len(parts) != 1 || parts[0].Answer != want {
		t.Fatalf("question = %+v, want the answer %s", parts, want)
	}
}

// A read that failed says nothing about the question, and the file may not change again.
func TestAFailedRolloutReadIsNoAnswer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "cx-eio", Dir: t.TempDir(), Kind: session.KindCodex}
	writeSlotRollout(t, m, "01a0ee31-0000-7000-8000-000000000014", askedLater("Pick a letter")...)
	asked, _ := time.Parse(time.RFC3339Nano, askedTS)
	fakeTmuxSession(t, asked.Add(-time.Minute))
	old := rolloutSection
	t.Cleanup(func() { rolloutSection = old })
	fail := 2
	rolloutSection = func(f *os.File, off, n int64) io.Reader {
		if fail > 0 {
			fail--
			return iotest.ErrReader(syscall.EIO)
		}
		return old(f, off, n)
	}
	if id, known := OpenQuestion(m); id != "" || known {
		t.Fatalf("OpenQuestion = %q, known %v from a file that could not be read", id, known)
	}
	fail = 1
	if got := PendingQuestionID(m); got != "call_a" {
		t.Fatalf("PendingQuestionID = %q with one read failed, want call_a", got)
	}
}

// Neither a session id nor a rollout that cannot be looked up means that nothing was asked.
func TestAFailedRolloutLookupIsNoAnswer(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	t.Setenv("HOME", t.TempDir())
	asked, _ := time.Parse(time.RFC3339Nano, askedTS)
	fakeTmuxSession(t, asked.Add(-time.Minute))
	m := session.Meta{Name: "cx-lookup", Dir: t.TempDir(), Kind: session.KindCodex}
	want := func(label, wantID string, wantKnown bool) {
		t.Helper()
		if id, known := OpenQuestion(m); id != wantID || known != wantKnown {
			t.Errorf("%s: OpenQuestion = %q, known %v; want %q, %v", label, id, known, wantID, wantKnown)
		}
	}
	const id = "01a0ee31-0000-7000-8000-000000000015"
	slot := session.UUID(m.Dir, m.Name)
	want("never started", "", true)
	sids.Write(slot, id)
	want("no rollout yet", "", true)
	writeSlotRollout(t, m, id, askedLater("Pick a letter")...)
	for label, path := range map[string]string{
		"session id": sids.Path(slot),
		"sessions":   filepath.Join(paths.HomeDir(), ".codex", "sessions"),
	} {
		rolloutPaths.forget(id)
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		want(label+" unreadable", "", false)
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
		want(label+" readable again", "call_a", true)
	}
	// The year moved to another disk, with a link in its place.
	years, _ := filepath.Glob(filepath.Join(paths.HomeDir(), ".codex", "sessions", "*"))
	disk := filepath.Join(t.TempDir(), "disk")
	if err := errors.Join(os.Mkdir(disk, 0o700), os.Rename(years[0], filepath.Join(disk, "year")), os.Symlink(filepath.Join(disk, "year"), years[0])); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{disk, filepath.Join(disk, "year")} { // the link's target cannot be looked up, or not be read
		rolloutPaths.forget(id)
		want("behind a link", "call_a", true)
		rolloutPaths.forget(id)
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		want("behind a link, unreadable", "", false)
		if err := os.Chmod(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// A process that starts later (the Stop hook's, a restarted Agent's) still finds the question.
func TestAFirstReadFindsAQuestionFarBack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "cx-cold", Dir: t.TempDir(), Kind: session.KindCodex}
	asked, _ := time.Parse(time.RFC3339Nano, askedTS)
	fakeTmuxSession(t, asked.Add(-time.Minute))
	const tail = 256 << 10
	// fill is one line of n bytes, its line break included.
	fill := func(n int) []byte {
		ln := callOutput("2026-12-29T02:26:00Z", "call_x", "")
		return callOutput("2026-12-29T02:26:00Z", "call_x", strings.Repeat("x", n-len(ln)-1))
	}
	ask := askedLater("Pick a letter")
	question := len(ask[2]) + 1
	after := question + len(ask[3]) + 1 // the question and the lines behind it
	n := 0
	check := func(name, want string, lines ...[]byte) {
		t.Helper()
		n++
		writeSlotRollout(t, m, fmt.Sprintf("01a0ee31-0000-7000-8000-0000000001%02d", n), lines...)
		if got := PendingQuestionID(m); got != want {
			t.Errorf("%s: PendingQuestionID = %q, want %q", name, got, want)
		}
	}
	with := func(before, behind int) [][]byte {
		return append(append([][]byte{fill(before)}, ask...), fill(behind))
	}
	check("far ahead of the tail", "call_a", append(with(300<<10, 300<<10), turnFailed("2026-12-29T02:26:01Z", "t9"))...)
	check("the tail starts with it", "call_a", with(1000, tail-after)...)
	check("the tail starts inside it", "call_a", with(1000, tail-after+question-20)...)
	// The turn that asked began ahead of the tail: another turn's end is not its own.
	other := [][]byte{taskStarted("2026-12-29T02:26:00Z", "t2"), turnAborted("2026-12-29T02:26:01Z", "t2")}
	behind := after + len(other[0]) + len(other[1]) + 2
	check("another turn was cut off", "call_a", ask[0], ask[1], fill(1000), ask[2], ask[3], other[0], other[1], fill(tail-behind-500))
	check("answered", "", append(ask, userSays("2026-12-29T02:26:00Z", "B please"), fill(300<<10))...)
}
