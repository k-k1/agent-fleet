package sessionx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// shareReadLimit is what a share reads of one /messages response (control-plane ownerGET).
const shareReadLimit = 16 << 20

type budgetPage struct {
	Messages    []transcript.Turn `json:"messages"`
	Cursor      int               `json:"cursor"`
	FirstLine   *int              `json:"firstLine"`
	HasMore     bool              `json:"hasMore"`
	PendingText string            `json:"pendingText"`
	size        int
}

func (p budgetPage) idxs() []int {
	var out []int
	for _, t := range p.Messages {
		out = append(out, t.Idx)
	}
	return out
}

// newBudgetSession is a live claude session holding lines, and a poll of its /messages.
func newBudgetSession(t *testing.T, lines []string) (sid string, poll func(query string) budgetPage) {
	t.Helper()
	home := withTempHome(t)
	const name = "budget_sess"
	fakeTmuxOnlyFor(t, session.TmuxName(name))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	sid = session.UUID(dir, name)
	writeFile(t, filepath.Join(home, ".claude", "projects", "p", sid+".jsonl"), strings.Join(lines, "\n")+"\n")
	return sid, func(query string) budgetPage {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+name+"/messages?"+query, nil)
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		HandleSessionMessages(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("?%s: status = %d, body = %s", query, rec.Code, rec.Body.String())
		}
		out := budgetPage{size: rec.Body.Len()}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
}

const budgetPrompt = `{"type":"user","message":{"role":"user","content":"go"}}`

func textLine(size int) string {
	return `{"type":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", size) + `"}]}}`
}

// editLine is a turn with no text at all whose edits are about 4.8 MB once serialized: "<" goes out
// as six bytes.
func editLine() string {
	side := strings.Repeat("<", 20000)
	edit := `{"old_string":"` + side + `","new_string":"` + side + `"}`
	edits := strings.TrimSuffix(strings.Repeat(edit+",", 20), ",")
	return `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"m1","name":"MultiEdit","input":{"file_path":"/r/a.html","edits":[` + edits + `]}}]}}`
}

func seq(lo, hi int) []int {
	var out []int
	for i := lo; i < hi; i++ {
		out = append(out, i)
	}
	return out
}

// An increment that does not fit is read in pieces: each poll carries on from the first line the
// last one could not send, so nothing is dropped and nothing comes twice.
func TestMessagesResumesAnIncrementThatDoesNotFit(t *testing.T) {
	for name, tc := range map[string]struct {
		line  string
		lines int
	}{
		"text":  {textLine(300 << 10), 11},
		"edits": {editLine(), 4},
	} {
		t.Run(name, func(t *testing.T) {
			lines := []string{budgetPrompt}
			for range tc.lines {
				lines = append(lines, tc.line)
			}
			_, poll := newBudgetSession(t, lines)
			var got []int
			since, polls := 1, 0
			for since < len(lines) {
				p := poll("since=" + itoa(since))
				if p.size >= shareReadLimit {
					t.Fatalf("since=%d: response is %d bytes, over the share's limit", since, p.size)
				}
				if p.Cursor <= since {
					t.Fatalf("since=%d: cursor = %d, want it further on", since, p.Cursor)
				}
				got = append(got, p.idxs()...)
				since = p.Cursor
				polls++
			}
			if !slices.Equal(got, seq(1, len(lines))) {
				t.Errorf("turns read = %v, want every line once in order", got)
			}
			if polls < 2 {
				t.Errorf("polls = %d, want the increment split", polls)
			}
		})
	}
}

// A window that does not fit keeps the newest turns and says where they begin, so the rest is paged
// in like older history: a tail window, a backward page and a reset alike.
func TestMessagesPagesBackOverWhatAWindowLeftOut(t *testing.T) {
	lines := []string{budgetPrompt}
	for range 6 {
		lines = append(lines, editLine())
	}
	_, poll := newBudgetSession(t, lines)
	for name, query := range map[string]string{"tail": "since=0&tail=1&limit=400", "reset": "since=999"} {
		t.Run(name, func(t *testing.T) {
			p := poll(query)
			var got []int
			for {
				if p.size >= shareReadLimit {
					t.Fatalf("response is %d bytes, over the share's limit", p.size)
				}
				if p.FirstLine == nil || len(p.Messages) == 0 || p.Messages[0].Idx != *p.FirstLine && *p.FirstLine != 0 {
					t.Fatalf("turns %v, firstLine %v, want firstLine at the oldest turn sent", p.idxs(), p.FirstLine)
				}
				got = append(p.idxs(), got...)
				if !p.HasMore {
					break
				}
				p = poll("before=" + itoa(*p.FirstLine) + "&limit=400")
			}
			if !slices.Equal(got, seq(0, len(lines))) {
				t.Errorf("turns read = %v, want every line once in order", got)
			}
		})
	}
}

// A load with no window parameters is not an increment: it keeps the newest turns.
func TestMessagesFullLoadKeepsTheNewest(t *testing.T) {
	lines := []string{budgetPrompt}
	for range 6 {
		lines = append(lines, textLine(300<<10))
	}
	_, poll := newBudgetSession(t, lines)
	p := poll("")
	if !slices.Equal(p.idxs(), seq(3, 7)) || p.Cursor != 7 || p.FirstLine != nil {
		t.Errorf("turns %v, cursor %d, firstLine %v, want the newest four and the cursor at the end", p.idxs(), p.Cursor, p.FirstLine)
	}
}

// A line that holds the cursor must not pin it while turns wait behind the budget: the same page
// would come back for good.
func TestMessagesGivesUpAHoldThatWouldRepeatThePage(t *testing.T) {
	const call = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"g1","name":"mcp__af_40ed9852__generate_image","input":{"prompt":"x"}}]}}`
	lines := []string{budgetPrompt, call}
	for range 9 {
		lines = append(lines, textLine(300<<10))
	}
	_, poll := newBudgetSession(t, lines)

	// The hold still applies to the first read, which moves the cursor up to the call.
	p := poll("since=0&tail=1&limit=400")
	if p.FirstLine == nil || *p.FirstLine <= 1 || p.Cursor != len(lines) {
		t.Fatalf("tail: firstLine %v, cursor %d, want the call left to paging and no hold for it", p.FirstLine, p.Cursor)
	}
	since := 0
	p = poll("since=0")
	if p.Cursor != len(lines) {
		t.Fatalf("full load: cursor = %d, want %d", p.Cursor, len(lines))
	}
	for since = 1; since < len(lines); since = p.Cursor {
		p = poll("since=" + itoa(since))
		if p.Cursor <= since {
			t.Fatalf("since=%d: cursor = %d, turns %v: the hold pins the cursor", since, p.Cursor, p.idxs())
		}
	}
}

// A pending question or plan is taken out of a response only while the cursor can stay at its line.
// With turns waiting it cannot, so the card's line is sent: taken out, it would never come again.
func TestMessagesKeepsAPendingCardWhoseLineCannotBeHeld(t *testing.T) {
	const (
		question = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"question":"which?","options":[{"label":"a"},{"label":"b"}]}]}}]}}`
		plan     = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q1","name":"ExitPlanMode","input":{"plan":"# P"}}]}}`
	)
	for name, tc := range map[string]struct {
		call    string
		pending func(sid string)
	}{
		"question": {question, func(sid string) {
			status.WritePendingQuestion(sid, json.RawMessage(`[{"question":"which?","options":[{"label":"a"},{"label":"b"}]}]`))
		}},
		"plan": {plan, func(sid string) { status.WritePendingPlanCall(sid, "# P", "q1") }},
	} {
		// The call at the line polled from, and one line later, where the first poll holds it.
		for _, before := range []int{0, 1} {
			t.Run(name+"/"+itoa(before), func(t *testing.T) {
				lines := []string{budgetPrompt}
				for range before {
					lines = append(lines, textLine(10))
				}
				at := len(lines)
				lines = append(lines, tc.call, editLine(), editLine())
				sid, poll := newBudgetSession(t, lines)
				tc.pending(sid)
				var got []int
				for since, polls := 1, 0; since < len(lines) && polls < 5; polls++ {
					p := poll("since=" + itoa(since))
					got = append(got, p.idxs()...)
					since = p.Cursor
				}
				if !slices.Contains(got, at) {
					t.Errorf("turns read = %v, want the pending call's line %d", got, at)
				}
			})
		}
	}
}

// The prose before a pending question travels beside the card until the transcript copy of it is
// sent: a question whose line still waits keeps it.
func TestMessagesKeepsPendingTextWhileTheQuestionWaits(t *testing.T) {
	const call = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"question":"which?","options":[{"label":"a"},{"label":"b"}]}]}}]}}`
	lines := []string{budgetPrompt, textLine(10), editLine(), editLine(), call}
	sid, poll := newBudgetSession(t, lines)
	status.WritePendingQuestion(sid, json.RawMessage(`[{"question":"which?","options":[{"label":"a"},{"label":"b"}]}]`))
	status.AppendPendingText(sid, "before I ask")
	if p := poll("since=1"); p.PendingText != "before I ask" || p.Cursor >= 4 {
		t.Errorf("pendingText %q, cursor %d, want the prose while the question waits", p.PendingText, p.Cursor)
	}
}

// A load that pages nothing back stops collecting at the text budget, so an old call left open
// further back does not hold the newest turns out of it.
func TestMessagesFullLoadIgnoresAnOpenCallBeyondTheBudget(t *testing.T) {
	lines := []string{budgetPrompt, bodilessCall}
	for range 6 {
		lines = append(lines, textLine(300<<10))
	}
	_, poll := newBudgetSession(t, lines)
	if p := poll(""); !slices.Equal(p.idxs(), seq(4, 8)) || p.Cursor != len(lines) {
		t.Errorf("turns %v, cursor %d, want the newest four", p.idxs(), p.Cursor)
	}
}

// A pending question older than a tail window's budget is left to paging: holding the cursor at it
// would bring the next poll's older turns in after the newer ones.
func TestMessagesTailDoesNotHoldBelowItsWindow(t *testing.T) {
	const call = `{"type":"assistant","message":{"content":[{"type":"text","text":"ask"},{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"question":"which?","options":[{"label":"a"},{"label":"b"}]}]}}]}}`
	lines := []string{budgetPrompt, call}
	for range 6 {
		lines = append(lines, textLine(300<<10))
	}
	sid, poll := newBudgetSession(t, lines)
	status.WritePendingQuestion(sid, json.RawMessage(`[{"question":"which?","options":[{"label":"a"},{"label":"b"}]}]`))
	p := poll("since=0&tail=1&limit=400")
	if p.Cursor != len(lines) || p.FirstLine == nil || *p.FirstLine != 4 {
		t.Errorf("cursor %d, firstLine %v, turns %v, want the cursor at the end", p.Cursor, p.FirstLine, p.idxs())
	}
}

func bigTurns(n, size int) []transcript.Turn {
	var out []transcript.Turn
	for i := range n {
		out = append(out, transcript.Turn{Role: "assistant", Idx: i * 2, Text: strings.Repeat("x", size)})
	}
	return out
}

func idxsOf(turns []transcript.Turn) []int {
	return budgetPage{Messages: turns}.idxs()
}

func TestFitTurns(t *testing.T) {
	turns := bigTurns(3, 1000)
	one := turnsWireSize(turns[:1])
	for _, tc := range []struct{ wire, want int }{{3*one + 8, 3}, {2*one + 4, 2}, {one - 1, 1}, {0, 1}} {
		for _, oldest := range []bool{true, false} {
			if got := fitTurns(turns, oldest, tc.wire); got != tc.want {
				t.Errorf("fitTurns(oldest=%v, wire=%d) = %d, want %d", oldest, tc.wire, got, tc.want)
			}
		}
	}
	// The turn that crosses the text budget is still taken.
	if got := fitTurns(bigTurns(8, 300<<10), true, turnWireBudget); got != 4 {
		t.Errorf("text budget took %d turns, want 4", got)
	}
}

// The other kinds' windows take the same budget, each with its own cursor.
func TestGenericWindowsResumeAndPageWithinTheBudget(t *testing.T) {
	all := bigTurns(10, 300<<10)
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }

	turns, cursor, _, _, _ := genericMessageWindow(all, q("since=1"), true)
	if len(turns) != 4 || turns[0].Idx != 2 || cursor != 5 {
		t.Errorf("count increment: turns %v, cursor %d, want four from position 1 and the cursor at 5", idxsOf(turns), cursor)
	}
	turns, cursor, firstLine, _, hasMore := genericMessageWindow(all, q("since=0&tail=1"), true)
	if len(turns) != 4 || cursor != 10 || firstLine != 6 || !hasMore {
		t.Errorf("count tail: turns %v, cursor %d, firstLine %d, want the newest four from 6", idxsOf(turns), cursor, firstLine)
	}
	turns, _, firstLine, _, _ = genericMessageWindow(all, q("before=6"), true)
	if len(turns) != 4 || turns[0].Idx != 4 || firstLine != 2 {
		t.Errorf("count page: turns %v, firstLine %d, want four below position 6, from 2", idxsOf(turns), firstLine)
	}

	turns, cursor, _, _, _ = stepIndexedMessageWindow(all, q("since=1"), true)
	if want := []int{0, 2, 4, 6, 8}; !slices.Equal(idxsOf(turns), want) || cursor != 10 {
		// position(1) is 1: the turn before it is refreshed, then four new ones fit.
		t.Errorf("indexed increment: turns %v, cursor %d, want %v and the cursor at 10", idxsOf(turns), cursor, want)
	}
	turns, cursor, _, _, _ = stepIndexedMessageWindow(all, q("since=0"), true)
	if len(turns) != 4 || turns[0].Idx != 12 || cursor != 19 {
		t.Errorf("indexed full load: turns %v, cursor %d, want the newest four", idxsOf(turns), cursor)
	}
}

// wireTurns are turns with no text whose serialized size is about six times size.
func wireTurns(n, size int) []transcript.Turn {
	var out []transcript.Turn
	for i := range n {
		out = append(out, transcript.Turn{Role: "assistant", Idx: i * 2,
			Parts: []transcript.Part{{Kind: "tool", Output: strings.Repeat("<", size)}}})
	}
	return out
}

// A step-indexed increment sends copies of turns the reader holds ahead of the new ones, and both
// come out of one budget.
func TestStepIndexedIncrementSharesOneBudget(t *testing.T) {
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }
	for _, tc := range []struct {
		size   int
		want   []int
		cursor int
	}{
		{700 << 10, []int{2}, 4},       // one new turn leaves no room for the copy
		{500 << 10, []int{0, 2}, 4},    // room for the copy and one new turn
		{200 << 10, []int{0, 2, 4}, 5}, // all of them
	} {
		all := wireTurns(3, tc.size)
		turns, cursor, _, _, _ := stepIndexedMessageWindow(all, q("since=1"), true)
		if !slices.Equal(idxsOf(turns), tc.want) || cursor != tc.cursor {
			t.Errorf("size %d: turns %v, cursor %d, want %v and %d", tc.size, idxsOf(turns), cursor, tc.want, tc.cursor)
		}
		if got := turnsWireSize(turns); got > turnWireBudget {
			t.Errorf("size %d: %d bytes of turns, over the budget", tc.size, got)
		}
	}
	// With nothing new the copy goes out however large it is.
	all := wireTurns(1, 1500<<10)
	if turns, _, _, _, _ := stepIndexedMessageWindow(all, q("since=1"), true); len(turns) != 1 {
		t.Errorf("refresh alone: turns %v, want the one", idxsOf(turns))
	}
}

// A step-indexed tail window and backward page name the oldest turn they sent.
func TestStepIndexedWindowsPageWithinTheBudget(t *testing.T) {
	q := func(s string) url.Values { v, _ := url.ParseQuery(s); return v }
	all := bigTurns(10, 300<<10)
	for query, want := range map[string]int{"since=0&tail=1": 12, "before=12": 4} {
		turns, _, firstLine, _, hasMore := stepIndexedMessageWindow(all, q(query), true)
		if len(turns) != 4 || firstLine != want || !hasMore {
			t.Errorf("?%s: turns %v, firstLine %d, want four from %d", query, idxsOf(turns), firstLine, want)
		}
	}
}

// The mirror polls about every second, so a poll that finds nothing new must not parse the whole
// transcript again: with 70 MB of it that was most of the Agent's CPU (#7430). A scan over all lines
// added to the handler shows here as allocations per line; it belongs in claude.ReadAggregates.
func TestAnUnchangedPollDoesNotParseTheTranscriptAgain(t *testing.T) {
	lines := []string{budgetPrompt}
	for i := range 3000 {
		id := itoa(i)
		lines = append(lines,
			`{"type":"assistant","uuid":"a`+id+`","parentUuid":"u`+id+`","message":{"content":[{"type":"tool_use","id":"b`+id+`","name":"Bash","input":{"command":"ls"}}]}}`,
			`{"type":"user","uuid":"r`+id+`","parentUuid":"a`+id+`","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"b`+id+`","content":"ok"}]}}`)
	}
	_, poll := newBudgetSession(t, lines)
	since := "since=" + itoa(len(lines))
	poll(since)
	perLine := testing.AllocsPerRun(3, func() { poll(since) }) / float64(len(lines))
	if perLine > 0.5 { // it does not read the file again either
		t.Errorf("a poll without news allocates %.1f times per line of the transcript", perLine)
	}
}
