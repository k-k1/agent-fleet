package sessionx

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/turnchange"
)

const turnChangesThread = "019f9830-cccc-7b43-a606-f61767644ccc"

// turnChangesSession is a codex session in a real repository, with a rollout and the recorder the
// Managed driver uses.
type turnChangesSession struct {
	t       *testing.T
	m       session.Meta
	slot    string
	rollout string
	clock   time.Time
}

func newTurnChangesSession(t *testing.T) *turnChangesSession {
	t.Helper()
	isolateAgentState(t)
	home := os.Getenv("HOME")
	s := &turnChangesSession{t: t, clock: time.Now().UTC().Add(-time.Minute)}
	s.m = session.Meta{Name: "tc", Kind: session.KindCodex, Driver: session.DriverManaged, Title: "t",
		Dir: filepath.Join(home, "repos", "r")}
	s.slot = session.UUID(s.m.Dir, s.m.Name)
	forgetSessionFiles(s.m.Name)
	t.Cleanup(func() { forgetSessionFiles(s.m.Name) })
	codex.RememberSid(s.slot, turnChangesThread)
	s.rollout = filepath.Join(home, ".codex", "sessions", "2026", "12", "21", "rollout-x-"+turnChangesThread+".jsonl")
	for _, d := range []string{s.m.Dir, filepath.Dir(s.rollout)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s.line("session_meta", fmt.Sprintf(`{"id":%q,"cwd":%q}`, turnChangesThread, s.m.Dir))
	s.git("init", "-q", "-b", "main")
	s.write("a.txt", "one\n")
	s.write("b.txt", "one\n")
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "base")
	return s
}

func (s *turnChangesSession) git(args ...string) {
	s.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = s.m.Dir
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (s *turnChangesSession) write(name, body string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.m.Dir, name), []byte(body), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s *turnChangesSession) line(kind, payload string) {
	s.t.Helper()
	f, err := os.OpenFile(s.rollout, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	defer f.Close()
	s.clock = s.clock.Add(time.Millisecond)
	fmt.Fprintf(f, `{"timestamp":%q,"type":%q,"payload":%s}`+"\n", s.clock.Format("2006-01-02T15:04:05.000Z"), kind, payload)
}

func (s *turnChangesSession) say(role, kind, text string) {
	s.line("response_item", fmt.Sprintf(`{"type":"message","role":%q,"content":[{"type":%q,"text":%q}]}`, role, kind, text))
}

// patch is an apply_patch edit: the write and the rollout record of it.
func (s *turnChangesSession) patch(name, from, to string) {
	s.write(name, to+"\n")
	s.line("response_item", fmt.Sprintf(`{"type":"custom_tool_call","name":"apply_patch","call_id":%q,"input":%q}`, s.clock.String(),
		"*** Begin Patch\n*** Update File: "+name+"\n@@\n-"+from+"\n+"+to+"\n*** End Patch"))
}

// turn runs body between the two comparisons and writes the turn's records around it.
func (s *turnChangesSession) turn(id string, body func()) {
	s.t.Helper()
	start, err := turnchange.Begin(context.Background(), s.slot, s.m.Dir)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := start.Bind(turnChangesThread, id); err != nil {
		s.t.Fatal(err)
	}
	s.clock = time.Now().UTC()
	s.line("event_msg", fmt.Sprintf(`{"type":"task_started","turn_id":%q}`, id))
	s.say("user", "input_text", "do "+id)
	body()
	s.say("assistant", "output_text", "did "+id)
	s.line("event_msg", fmt.Sprintf(`{"type":"task_complete","turn_id":%q}`, id))
	time.Sleep(5 * time.Millisecond) // the end is later than every millisecond stamp written above
	if err := turnchange.Finish(context.Background(), s.slot, turnChangesThread, id); err != nil {
		s.t.Fatal(err)
	}
}

type turnChangesPage struct {
	Files       []transcript.FileTouch
	TurnChanges []turnChangeWire
	Tasks       []transcript.Task
	AggSig      string
	AggSame     bool
	Answers     map[string]struct{ Text string }
	Cursor      int
}

func (s *turnChangesSession) read(query string) turnChangesPage {
	s.t.Helper()
	rec := httptest.NewRecorder()
	handleGenericMessages(rec, httptest.NewRequest("GET", "/messages?"+query, nil), s.m, false, "idle")
	var p turnChangesPage
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != 200 {
		s.t.Fatalf("messages: %d %v", rec.Code, err)
	}
	return p
}

// fileRows is "<rel> <verb> x<count> +<added>", with a * for a file only a comparison names.
func fileRows(files []transcript.FileTouch) []string {
	var out []string
	for _, f := range files {
		row := fmt.Sprintf("%s %s x%d +%d", f.Rel, f.Verb, f.Count, f.Added)
		if f.Compared {
			row += " *"
		}
		out = append(out, row)
	}
	slices.Sort(out)
	return out
}

func turnRows(turns []turnChangeWire) []string {
	var out []string
	for _, c := range turns {
		row := c.Turn + ":"
		for _, f := range c.Files {
			row += " " + f.Verb + " " + strings.TrimPrefix(f.Path, "repos/r/")
		}
		if c.Partial {
			row += " partial"
		}
		out = append(out, row)
	}
	return out
}

func wantRows(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func TestMessagesShowWhatAShellCommandWrote(t *testing.T) {
	for _, tc := range []struct {
		name  string
		turn  func(s *turnChangesSession)
		files []string
		turns []string
	}{
		{"apply_patch alone", func(s *turnChangesSession) { s.patch("a.txt", "one", "two") },
			[]string{"a.txt edit x1 +1"}, nil},
		{"a shell write beside a patch", func(s *turnChangesSession) {
			s.patch("a.txt", "one", "two")
			s.write("gen.txt", "x\n")
		}, []string{"a.txt edit x1 +1", "gen.txt add x1 +0 *"}, []string{"t1: add gen.txt"}},
		{"a patched file the shell writes too", func(s *turnChangesSession) {
			s.patch("a.txt", "one", "two")
			s.write("a.txt", "three\n")
		}, []string{"a.txt edit x1 +1"}, nil},
		{"a patched file the shell deletes", func(s *turnChangesSession) {
			s.patch("a.txt", "one", "two")
			s.git("rm", "-qf", "a.txt")
		}, []string{"a.txt delete x1 +1"}, nil},
		{"committed in the same turn", func(s *turnChangesSession) {
			s.write("b.txt", "two\n")
			s.write("gen.txt", "x\n")
			s.git("add", "-A")
			s.git("commit", "-q", "-m", "work")
		}, []string{"b.txt edit x1 +0 *", "gen.txt add x1 +0 *"}, []string{"t1: edit b.txt add gen.txt"}},
		// Nothing tells a concurrent edit from the turn's own: it is listed, and marked.
		{"a concurrent edit", func(s *turnChangesSession) {
			s.patch("a.txt", "one", "two")
			s.write("someone-else.txt", "x\n")
		}, []string{"a.txt edit x1 +1", "someone-else.txt add x1 +0 *"}, []string{"t1: add someone-else.txt"}},
		{"an upstream update", func(s *turnChangesSession) {
			s.git("merge", "-q", "--ff-only", "upstream")
			s.write("gen.txt", "x\n")
		}, []string{"gen.txt add x1 +0 *"}, []string{"t1: add gen.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTurnChangesSession(t)
			s.git("checkout", "-q", "-b", "upstream")
			s.write("upstream.txt", "x\n")
			s.git("add", "-A")
			s.git("commit", "-q", "-m", "upstream")
			s.git("checkout", "-q", "main")
			s.turn("t1", func() { tc.turn(s) })
			p := s.read("since=0&tail=1")
			wantRows(t, "files", fileRows(p.Files), tc.files...)
			wantRows(t, "turnChanges", turnRows(p.TurnChanges), tc.turns...)
		})
	}
}

// Over several turns a file is one row: each turn counts once, and the newest one says what the
// file is now.
func TestComparedFileKeepsOneRowAcrossTurns(t *testing.T) {
	s := newTurnChangesSession(t)
	s.turn("t1", func() { s.write("a.txt", "two\n"); s.write("gone.txt", "x\n") })
	s.read("since=0&tail=1") // the fold holds t1 before t2 exists
	s.turn("t2", func() { s.patch("a.txt", "two", "three") })
	s.turn("t3", func() {
		s.git("rm", "-qf", "a.txt")
		if err := os.Remove(filepath.Join(s.m.Dir, "gone.txt")); err != nil {
			t.Fatal(err)
		}
	})
	for range 2 { // a poll that brings nothing new must not count anything again
		p := s.read("since=0&tail=1")
		wantRows(t, "files", fileRows(p.Files), "a.txt delete x3 +1", "gone.txt delete x2 +0 *")
		wantRows(t, "turnChanges", turnRows(p.TurnChanges),
			"t1: edit a.txt add gone.txt", "t3: delete a.txt delete gone.txt")
	}
}

// An older comparison must not undo what a later edit by name says.
func TestLaterPatchOutranksAnEarlierComparison(t *testing.T) {
	s := newTurnChangesSession(t)
	s.turn("t1", func() { s.git("rm", "-qf", "a.txt") })
	s.turn("t2", func() { s.patch("a.txt", "one", "two") })
	p := s.read("since=0&tail=1")
	// The comparison of t2 agrees that the file is there again.
	wantRows(t, "files", fileRows(p.Files), "a.txt add x2 +1")

	e := &fileAggEntry{acc: map[string]*transcript.FileTouch{}, named: map[turnFile]bool{}}
	roots := snapshotFileRoots()
	abs := filepath.Join(resolvedRoot(s.m.Dir), "a.txt")
	foldFileEdits(e, []transcript.FileEdit{{Path: abs, Verb: "edit", TS: "2026-12-21T10:00:02Z", Idx: 9, Turn: "t2"}}, roots)
	overlayTurnChanges(e, []transcript.TurnChange{{Turn: "t1", Root: s.m.Dir,
		EndedAt: time.Date(2026, 12, 21, 10, 0, 1, 0, time.UTC),
		Files:   []transcript.TurnChangeFile{{Path: "a.txt", Verb: "delete"}}}}, map[string]int{"t1": 4}, roots)
	if row := e.acc[abs]; row.Verb != "edit" || row.LastIdx != 9 || row.Count != 2 {
		t.Errorf("row = %+v, want the later edit's verb and place", row)
	}
}

// The comparison is recorded after the turn's last line was already polled, so it has to reach a
// client that holds that line, and a client that holds everything is not sent it again.
func TestTurnChangesReachAClientThatHoldsTheTurn(t *testing.T) {
	s := newTurnChangesSession(t)
	s.turn("t1", func() { s.write("gen.txt", "x\n") })
	first := s.read("since=0&tail=1")
	if first.AggSig == "" || len(first.TurnChanges) != 1 {
		t.Fatalf("first read = %+v", first)
	}
	held := fmt.Sprintf("since=%d&agg=%s", first.Cursor, first.AggSig)
	if p := s.read(held); !p.AggSame || p.TurnChanges != nil || p.Files != nil || p.Tasks != nil {
		t.Errorf("an unchanged poll = %+v, want aggSame alone", p)
	}
	s.turn("t2", func() { s.write("gen2.txt", "x\n") })
	if p := s.read(held); p.AggSame || len(p.TurnChanges) != 2 || len(p.Files) != 2 {
		t.Errorf("the poll after t2 = %+v, want both turns", p)
	}
}

func TestTurnChangesAreBounded(t *testing.T) {
	setupHome(t)
	files := func(turn string, n int) (out []transcript.TurnChangeFile) {
		for i := range n {
			out = append(out, transcript.TurnChangeFile{Path: fmt.Sprintf("%s/%04d", turn, i), Verb: "add"})
		}
		return out
	}
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	changes := []transcript.TurnChange{{Turn: "empty", Root: "/h/repos/r", EndedAt: at, Partial: true}}
	for i := range 30 {
		id := fmt.Sprintf("t%02d", i)
		changes = append(changes, transcript.TurnChange{Turn: id, Root: "/h/repos/r",
			EndedAt: at.Add(time.Duration(i+1) * time.Minute), Files: files(id, maxTurnChangeFiles+i%2)})
	}
	s := &editScript{all: []transcript.FileEdit{edit(0, "/h/repos/r/mine.txt", "2026-12-21T09:00:00Z", "edit", 1, 0)}}
	rows, turns := sessionFilesWithChanges(t.Name(), "/h/repos/r", "/t.jsonl", "head", 1, 1, s.fn, changes, nil)

	if len(rows) != maxTrackedFiles || rows[0].Rel != "t29/0000" {
		t.Errorf("%d rows, the first %q; want %d with the newest turn first", len(rows), rows[0].Rel, maxTrackedFiles)
	}
	if !slices.ContainsFunc(rows, func(r transcript.FileTouch) bool { return r.Rel == "mine.txt" }) {
		t.Error("the comparisons pushed out a file the transcript names")
	}
	if len(turns) != maxTurnChangesTotal/maxTurnChangeFiles || turns[len(turns)-1].Turn != "t29" {
		t.Fatalf("%d turns up to %s", len(turns), turns[len(turns)-1].Turn)
	}
	for _, c := range turns[len(turns)-2:] {
		if len(c.Files) != maxTurnChangeFiles || c.Partial != (c.Turn == "t29") {
			t.Errorf("%s: %d files, partial %v", c.Turn, len(c.Files), c.Partial)
		}
	}
	// The changes of the call before must not have stayed in the cached fold.
	if rows, turns := sessionFilesWithChanges(t.Name(), "/h/repos/r", "/t.jsonl", "head", 1, 1, s.fn, changes[:1], nil); len(rows) != 1 || len(turns) != 1 || !turns[0].Partial {
		t.Errorf("%d rows and %+v, want mine.txt alone and the turn with missing paths", len(rows), turns)
	}
}

// An answer lands without a file change or a new turn, so it has to move the digest by itself: a
// client that is told "same" keeps the answers it holds.
func TestLateAnswerMovesTheAggregateDigest(t *testing.T) {
	s := newTurnChangesSession(t)
	s.turn("t1", func() {
		s.write("b.txt", "two\n") // named by no edit: what makes the reader send a digest
		s.line("response_item", `{"type":"function_call","name":"request_user_input_async","call_id":"call_q","arguments":"{\"questions\":[{\"title\":\"Which?\"}]}"}`)
	})
	before := s.read("since=2")
	if before.AggSig == "" || len(before.Answers) != 0 {
		t.Fatalf("before the answer: %+v", before)
	}
	s.line("event_msg", `{"type":"task_started","turn_id":"t2"}`) // or the reply would move t1's row
	s.say("user", "input_text", "<send_user_message_question_reply>\n"+
		`[{"answer":"Cat","questionItemId":"[\"request_user_input_async\",\"call_q\",0]"}]`+"\n</send_user_message_question_reply>")
	after := s.read("since=2&agg=" + before.AggSig)
	if after.AggSame || after.Answers["call_q"].Text != "Cat" {
		t.Fatalf("after the answer: %+v", after)
	}
	if held := s.read("since=2&agg=" + after.AggSig); !held.AggSame || len(held.Answers) != 0 {
		t.Fatalf("held: %+v", held)
	}
}
