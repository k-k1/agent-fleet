package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// TestCollectTurnsWindow checks that a windowed read returns turns in chronological order
// carrying their ABSOLUTE line index (stable across windows/pages), for a sub-range and
// for the whole file.
func TestCollectTurnsWindow(t *testing.T) {
	asst := func(text string) string {
		return `{"type":"assistant","message":{"content":[{"type":"text","text":"` + text + `"}]}}`
	}
	user := func(text string) string {
		return `{"type":"user","message":{"content":"` + text + `"}}`
	}
	toLines := func(ss ...string) [][]byte {
		out := make([][]byte, 0, len(ss))
		for _, s := range ss {
			out = append(out, []byte(s))
		}
		return out
	}
	lines := toLines(user("u0"), asst("a1"), user("u2"), asst("a3"), user("u4"))

	got := CollectTurns(lines, 2, 5) // window [2,5): u2, a3, u4
	wantIdx := []int{2, 3, 4}
	wantText := []string{"u2", "a3", "u4"}
	if len(got) != 3 {
		t.Fatalf("window len=%d want 3 (%+v)", len(got), got)
	}
	for i := range got {
		if got[i].Idx != wantIdx[i] || got[i].Text != wantText[i] {
			t.Errorf("turn[%d] = idx %d %q, want idx %d %q", i, got[i].Idx, got[i].Text, wantIdx[i], wantText[i])
		}
	}

	all := CollectTurns(lines, 0, len(lines)) // whole file, chronological, idx from 0
	if len(all) != 5 || all[0].Idx != 0 || all[0].Text != "u0" || all[4].Idx != 4 || all[4].Text != "u4" {
		t.Errorf("full window mismatch: %+v", all)
	}
}

// TestCollectTasks folds a transcript's TaskCreate/TaskUpdate calls (incremental,
// unlike TodoWrite) back into the current ToDo list: sequential ids, a tasks[] batch,
// status/subject merges, and ignoring the hash-id TaskStop / read-only TaskList.
func TestCollectTasks(t *testing.T) {
	asstTool := func(name, input string) string {
		return `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"` + name + `","input":` + input + `}]}}`
	}
	toLines := func(ss ...string) [][]byte {
		out := make([][]byte, 0, len(ss))
		for _, s := range ss {
			out = append(out, []byte(s))
		}
		return out
	}

	lines := toLines(
		asstTool("TaskCreate", `{"subject":"A","activeForm":"doing A"}`),                           // #1
		asstTool("TaskCreate", `{"tasks":[{"subject":"B"},{"subject":"C","activeForm":"C-ing"}]}`), // #2, #3
		asstTool("TaskList", `{}`),                                                     // read: ignored
		asstTool("TaskStop", `{"task_id":"b6ivf5eax"}`),                                // bg-agent stop: ignored
		asstTool("TaskUpdate", `{"taskId":"1","status":"completed"}`),                  // A done
		asstTool("TaskUpdate", `{"taskId":"2","status":"in_progress","subject":"B2"}`), // B active + renamed
		`{"type":"user","message":{"content":"noise"}}`,
	)

	got := CollectTasks(lines)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3 (%v)", len(got), got)
	}
	want := []transcript.Task{
		{ID: "1", Subject: "A", Active: "doing A", Status: "completed"},
		{ID: "2", Subject: "B2", Active: "", Status: "in_progress"},
		{ID: "3", Subject: "C", Active: "C-ing", Status: "pending"},
	}
	for i, w := range want {
		g := got[i]
		if g.ID != w.ID || g.Subject != w.Subject || g.Active != w.Active || g.Status != w.Status {
			t.Errorf("task[%d] = %+v, want %+v", i, g, w)
		}
	}

	if got := CollectTasks(toLines(`{"type":"user","message":{"content":"hi"}}`)); len(got) != 0 {
		t.Errorf("no Task calls: want empty, got %v", got)
	}
}

// TestSendUserFilePart checks that a SendUserFile tool_use becomes a "userfile" part
// carrying its (raw, unresolved) paths + caption, while empty/whitespace paths drop and
// an all-empty files list falls back to a plain tool trace.
func TestSendUserFilePart(t *testing.T) {
	asstTool := func(input string) []byte {
		return []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"SendUserFile","input":` + input + `}]}}`)
	}

	turn, ok := parseTurn(asstTool(`{"files":["repos/x/report.md"," /tmp/a.png ",""],"caption":"見て"}`), 0)
	if !ok || len(turn.Parts) != 1 {
		t.Fatalf("parse: ok=%v parts=%d (%+v)", ok, len(turn.Parts), turn.Parts)
	}
	p := turn.Parts[0]
	if p.Kind != "userfile" || p.Caption != "見て" {
		t.Fatalf("part = kind %q caption %q, want userfile/見て", p.Kind, p.Caption)
	}
	if len(p.Files) != 2 || p.Files[0] != "repos/x/report.md" || p.Files[1] != "/tmp/a.png" {
		t.Errorf("files = %v, want [repos/x/report.md /tmp/a.png]", p.Files)
	}

	// No usable files → not a userfile part (falls through to a faint tool trace).
	turn, ok = parseTurn(asstTool(`{"files":[""," "]}`), 0)
	if !ok || len(turn.Parts) != 1 || turn.Parts[0].Kind != "tool" {
		t.Errorf("empty files: want a single tool part, got ok=%v %+v", ok, turn.Parts)
	}
}

func TestClaudeDelegationPart(t *testing.T) {
	lines := [][]byte{
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"a1","name":"Agent","input":{"description":"調査する","prompt":"詳しく調べて","subagent_type":"Explore","model":"haiku"}}]}}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a1","content":"調査結果です"}]}}`),
	}
	turns := CollectTurns(lines, 0, len(lines))
	if len(turns) != 1 || len(turns[0].Parts) != 1 {
		t.Fatalf("turns = %+v, want one delegation turn", turns)
	}
	p := turns[0].Parts[0]
	if p.Kind != "delegation" || p.Info != "調査する" || p.Prompt != "詳しく調べて" ||
		p.AgentType != "Explore" || p.Model != "haiku" || p.Status != "completed" || p.Output != "調査結果です" {
		t.Fatalf("delegation = %+v", p)
	}

	background := [][]byte{
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"bg1","name":"Agent","input":{"description":"並列調査","prompt":"調べて","subagent_type":"Explore","run_in_background":true}}]}}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"bg1","content":"agent launched"}]}}`),
	}
	bg := CollectTurns(background, 0, len(background))[0].Parts[0]
	if bg.Status != "requested" || bg.Output != "" {
		t.Fatalf("background delegation = %+v, want requested without launch acknowledgement", bg)
	}
}

// TestCollectInteractionAnswers models the reported "an AUQ answer never reaches the mirror" bug:
// claude writes an AskUserQuestion tool_use at ASK time and its tool_result lands many
// lines later (bookkeeping in between), so a live increment / page boundary can split them
// and CollectTurns' window-local resolution leaves the question unanswered. The
// whole-transcript map recovers the answer regardless of any window.
func TestCollectInteractionAnswers(t *testing.T) {
	lines := [][]byte{
		[]byte(`{"type":"assistant","message":{"content":[{"type":"text","text":"どちらにしますか"}]}}`),
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"header":"範囲","question":"どれ","options":[{"label":"全部"},{"label":"一部"}]}]}}]}}`),
		// Bookkeeping the CLI writes while the question is pending (a real ~10-min gap here).
		[]byte(`{"type":"custom-title","title":"x"}`),
		[]byte(`{"type":"mode","mode":"normal"}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"q1","content":"Your questions have been answered: \"どれ\"=\"全部\". You can now continue."}]}}`),
		// A plan and a foreground/background delegation, to lock in the three tool classes.
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{"plan":"# Plan"}}]}}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":"User approved the plan"}]}}`),
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"bg1","name":"Agent","input":{"description":"並列","prompt":"go","subagent_type":"Explore","run_in_background":true}}]}}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"bg1","content":"agent launched"}]}}`),
	}
	ans := CollectInteractionAnswers(lines)
	if got := ans["q1"]; got.Text != `Your questions have been answered: "どれ"="全部". You can now continue.` || got.Declined {
		t.Errorf("question answer = %+v", got)
	}
	if got := ans["p1"]; got.Text != "User approved the plan" || got.Declined {
		t.Errorf("plan answer = %+v", got)
	}
	// A background delegation only ever gets a launch ack, never a final report — excluded,
	// mirroring assistantParts' QID gating, so its card is never falsely marked completed.
	if _, ok := ans["bg1"]; ok {
		t.Errorf("background delegation must not be in the map: %v", ans["bg1"])
	}
	// The split that triggers the bug: a window with the question but NOT its tool_result
	// yields an empty in-window Answer — which the map then covers.
	split := CollectTurns(lines, 0, 4) // holds q1's tool_use (line 1), not its result (line 4)
	var q *transcript.Part
	for i := range split {
		for pi := range split[i].Parts {
			if split[i].Parts[pi].Kind == "question" {
				q = &split[i].Parts[pi]
			}
		}
	}
	if q == nil || q.Answer != "" {
		t.Fatalf("windowed question = %+v, want present with empty Answer", q)
	}
	if ans[q.QID].Text == "" {
		t.Errorf("map must carry the answer for the split-out question qid %q", q.QID)
	}
}

// TestCollectInteractionAnswers_Declined pins the fix for "the card reads as answered while
// its content is the decline boilerplate" (docs/build/92 §92.1.3): an Escape/interrupt out of AskUserQuestion
// (e.g. the preview free-text bug — a free-text answer lands on the unnumbered "Chat
// about this" row and Enter activates it) surfaces as an is_error tool_result carrying
// claude's own "wants to clarify"/"(No answer provided)" boilerplate — real transcript
// text, captured from the reported session. That must be flagged Declined so the
// Console can badge it as declined instead of rendering it as an answered card.
func TestCollectInteractionAnswers_Declined(t *testing.T) {
	// Real transcript text (captured from the reported session) contains nested quotes and
	// newlines, so build the JSON line with json.Marshal instead of hand-quoting it.
	declineText := "The user doesn't want to proceed with this tool use. The tool use was rejected " +
		"(eg. if it was a file edit, the new_string was NOT written to the file). To tell you how " +
		"to proceed, the user said:\nThe user wants to clarify these questions.\n\n    " +
		"Questions asked:\n- \"どれにしますか？\"\n  (No answer provided)"
	declineResult, err := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"content": []map[string]any{{"type": "tool_result", "tool_use_id": "q1", "is_error": true, "content": declineText}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := [][]byte{
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion","input":{"questions":[{"header":"方式","question":"どれにしますか？","options":[{"label":"案A"},{"label":"案B"}]}]}}]}}`),
		declineResult,
		// A genuine free-text answer also has is_error=false normally, but even an
		// unrelated is_error tool_result (e.g. a validation failure) must not be
		// misread as a decline — only THIS specific boilerplate should flag it.
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q2","name":"AskUserQuestion","input":{"questions":[{"header":"方式","question":"別の質問","options":[{"label":"案A"},{"label":"案B"}]}]}}]}}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"q2","is_error":true,"content":"malformed AskUserQuestion input"}]}}`),
	}
	// The shape the Console's Cancel actually produces (measured 2026-08-31, taken from a real
	// transcript). Unlike declineText above it does NOT contain "(No answer provided)": Cancel
	// interrupts the turn, so claude writes it as "the tool was rejected" rather than "the
	// question went unanswered". Missing this shape is what made a cancelled question call
	// itself answered, with this boilerplate sitting in the answer field.
	lines = append(lines,
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q3","name":"AskUserQuestion","input":{"questions":[{"header":"方式","question":"三つ目","options":[{"label":"案A"}]}]}}]}}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"q3","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."}]}}`),
	)
	ans := CollectInteractionAnswers(lines)
	if got := ans["q1"]; !got.Declined {
		t.Errorf("q1 = %+v, want Declined=true (claude's decline boilerplate)", got)
	}
	if got := ans["q3"]; !got.Declined {
		t.Errorf("q3 = %+v, want Declined=true (the Console's Cancel rejects the tool)", got)
	}
	if got := ans["q2"]; got.Declined {
		t.Errorf("q2 = %+v, want Declined=false (is_error alone isn't a decline)", got)
	}

	// Same signal must reach CollectTurns' window-local resolution (Part.Declined), not
	// only the whole-transcript map — a live window that holds both the tool_use and its
	// declined tool_result must not wait for the Console's late patch to show it.
	turns := CollectTurns(lines, 0, len(lines))
	var q1 *transcript.Part
	for i := range turns {
		for pi := range turns[i].Parts {
			if turns[i].Parts[pi].QID == "q1" {
				q1 = &turns[i].Parts[pi]
			}
		}
	}
	if q1 == nil || !q1.Declined {
		t.Fatalf("windowed q1 = %+v, want Declined=true", q1)
	}
}

// TestQuestionOptionPreview pins the option `preview` — the mockup an agent attaches so
// the choices can be compared — surviving into the question part. It used to be dropped
// by transcript.Option, leaving the mirror with two labels whose difference was visible
// only in the CLI. Whitespace is the content here, so it must arrive byte-for-byte.
func TestQuestionOptionPreview(t *testing.T) {
	line := []byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"q1","name":"AskUserQuestion",` +
		`"input":{"questions":[{"header":"様式","question":"どれ","options":[` +
		`{"label":"左レール","description":"縦に並べる","preview":"┌───┬───┐\n│ a │ b │\n└───┴───┘"},` +
		`{"label":"タブのまま"}]}]}}]}}`)
	turn, ok := parseTurn(line, 0)
	if !ok || len(turn.Parts) == 0 || turn.Parts[0].Kind != "question" {
		t.Fatalf("question turn = %+v", turn)
	}
	opts := turn.Parts[0].Questions[0].Options
	if want := "┌───┬───┐\n│ a │ b │\n└───┴───┘"; opts[0].Preview != want {
		t.Errorf("preview = %q, want %q", opts[0].Preview, want)
	}
	if opts[1].Preview != "" {
		t.Errorf("option without a preview must stay empty, got %q", opts[1].Preview)
	}
}

// TestQueuedCommandTurn checks that a mid-run steering prompt — logged only as an
// attachment/queued_command event, never as a user line (claude ≥2.1.207) — parses
// into a plain user turn, and that non-human / non-queued attachments stay invisible.
//
// It also pins AnchorID as empty: setting it puts the "branch from here" affordance on the
// turn, and cutIndex refuses anything but type:"user", so the request always 400s (reproduced
// in a real session).
func TestQueuedCommandTurn(t *testing.T) {
	line := []byte(`{"type":"attachment","uuid":"f023bf25-4b3e-4d2d-aad3-f601d9a035c2","attachment":{"type":"queued_command","prompt":" origin/mainをマージして ","commandMode":"prompt","origin":{"kind":"human"}},"timestamp":"2026-07-11T09:16:51.851Z","gitBranch":"feat/x","cwd":"/w"}`)
	turn, ok := parseTurn(line, 7)
	if !ok {
		t.Fatalf("queued_command: not parsed")
	}
	if turn.Role != "user" || turn.Text != "origin/mainをマージして" || turn.Idx != 7 ||
		turn.TS != "2026-07-11T09:16:51.851Z" || turn.Branch != "feat/x" || turn.Cwd != "/w" {
		t.Errorf("turn = %+v", turn)
	}
	if turn.AnchorID != "" {
		t.Errorf("AnchorID = %q, want empty (a mid-run interruption cannot be a fork point)", turn.AnchorID)
	}
	if len(turn.Parts) != 1 || turn.Parts[0].Kind != "text" || turn.Parts[0].Text != "origin/mainをマージして" {
		t.Errorf("parts = %+v", turn.Parts)
	}

	for name, ln := range map[string]string{
		"other attachment": `{"type":"attachment","attachment":{"type":"task_reminder"}}`,
		"non-human origin": `{"type":"attachment","attachment":{"type":"queued_command","prompt":"x","origin":{"kind":"assistant"}}}`,
		"empty prompt":     `{"type":"attachment","attachment":{"type":"queued_command","prompt":"  ","origin":{"kind":"human"}}}`,
	} {
		if _, ok := parseTurn([]byte(ln), 0); ok {
			t.Errorf("%s: parsed as a turn, want dropped", name)
		}
	}
}

// TestCollectQueued reconstructs the live mid-run queue: enqueue adds, remove drops its
// first match, a content-less op clears, and a real user prompt line clears leftovers
// (while tool_result / meta user lines don't).
func TestCollectQueued(t *testing.T) {
	qop := func(op, content string) string {
		return `{"type":"queue-operation","operation":"` + op + `","content":"` + content + `"}`
	}
	toLines := func(ss ...string) [][]byte {
		out := make([][]byte, 0, len(ss))
		for _, s := range ss {
			out = append(out, []byte(s))
		}
		return out
	}

	got := CollectQueued(toLines(qop("enqueue", "a"), qop("enqueue", "b"), qop("remove", "a")))
	if len(got) != 1 || got[0] != "b" {
		t.Errorf("enqueue/remove: got %v, want [b]", got)
	}

	// tool_result and meta user lines keep the queue; a real prompt clears it.
	got = CollectQueued(toLines(
		qop("enqueue", "a"),
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
		`{"type":"user","isMeta":true,"message":{"content":"<command-name>/foo</command-name>"}}`,
	))
	if len(got) != 1 || got[0] != "a" {
		t.Errorf("tool_result/meta: got %v, want [a]", got)
	}
	got = CollectQueued(toLines(qop("enqueue", "a"), `{"type":"user","message":{"content":"next prompt"}}`))
	if len(got) != 0 {
		t.Errorf("user prompt should clear stale queue, got %v", got)
	}

	// A content-less queue op clears everything.
	got = CollectQueued(toLines(qop("enqueue", "a"), qop("enqueue", "b"), `{"type":"queue-operation","operation":"clear"}`))
	if len(got) != 0 {
		t.Errorf("clear: got %v, want empty", got)
	}
}

func TestHasConversation(t *testing.T) {
	toLines := func(ss ...string) [][]byte {
		out := make([][]byte, 0, len(ss))
		for _, s := range ss {
			out = append(out, []byte(s))
		}
		return out
	}
	cases := []struct {
		name  string
		lines [][]byte
		want  bool
	}{
		{"empty", nil, false},
		{"bridge stub only", toLines(`{"type":"bridge-session"}`, `{"type":"summary","summary":"x"}`), false},
		{"has user turn", toLines(`{"type":"summary"}`, `{"type":"user","message":{"content":"hi"}}`), true},
		{"has assistant turn", toLines(`{"type":"assistant","message":{"content":[]}}`), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := HasConversation(c.lines); got != c.want {
				t.Fatalf("HasConversation = %v, want %v", got, c.want)
			}
		})
	}
}

// TestReadJSONLLinesPartialTail pins the cursor-safety rule: a line that is still being
// written must not be counted. claude appends in 4 KiB chunks, so a poll can read a log
// mid-line; counting the fragment would advance /messages' cursor (= line count) past a
// line the parser can't read, and the client — which only ever asks for lines AFTER its
// cursor — would never receive that turn (the bug that lost a session's first prompt and
// left its optimistic echo stuck in the mirror's "awaiting sync" pending state).
func TestReadJSONLLinesPartialTail(t *testing.T) {
	write := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "x.jsonl")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	user := `{"type":"user","message":{"content":"hi"}}`
	asst := `{"type":"assistant","message":{"content":[{"type":"text","text":"yo"}]}}`

	t.Run("complete file keeps every line", func(t *testing.T) {
		got := readJSONLLines(write(t, user+"\n"+asst+"\n"))
		if len(got) != 2 {
			t.Fatalf("len=%d want 2 (%q)", len(got), got)
		}
	})
	t.Run("half-written last line is not a line yet", func(t *testing.T) {
		// The mid-write state: two whole events, then the first 4 KiB chunk of a third.
		got := readJSONLLines(write(t, user+"\n"+asst+"\n"+user[:20]))
		if len(got) != 2 {
			t.Fatalf("len=%d want 2 — the fragment must not advance the cursor (%q)", len(got), got)
		}
		if string(got[0]) != user || string(got[1]) != asst {
			t.Fatalf("kept lines = %q, want the two complete events", got)
		}
	})
	t.Run("nothing but a fragment reads as empty", func(t *testing.T) {
		if got := readJSONLLines(write(t, user[:20])); len(got) != 0 {
			t.Fatalf("len=%d want 0 (%q)", len(got), got)
		}
	})
}

func TestCollectFileEdits(t *testing.T) {
	line := func(ts, cwd string, sidechain bool, blocks string) string {
		s := `{"type":"assistant","timestamp":"` + ts + `","cwd":"` + cwd + `"`
		if sidechain {
			s += `,"isSidechain":true`
		}
		return s + `,"message":{"content":[` + blocks + `]}}`
	}
	tool := func(name, input string) string {
		return `{"type":"tool_use","name":"` + name + `","input":` + input + `}`
	}
	toLines := func(ss ...string) [][]byte {
		out := make([][]byte, 0, len(ss))
		for _, s := range ss {
			out = append(out, []byte(s))
		}
		return out
	}

	lines := toLines(
		`{"type":"user","message":{"content":"直して"}}`,
		line("2026-08-17T10:00:00Z", "/h/repos/r", false,
			tool("Edit", `{"file_path":"/h/repos/r/a.ts","old_string":"x","new_string":"y"}`)+","+
				tool("Bash", `{"command":"ls"}`)), // no file coordinate → not an edit
		line("2026-08-17T10:01:00Z", "/h/repos/r", true,
			tool("Write", `{"file_path":"b.ts","content":"1\n2\n"}`)),
		line("2026-08-17T10:02:00Z", "/h/repos/r", false,
			tool("Read", `{"file_path":"/h/repos/r/a.ts"}`)), // reads carry file_path but aren't edits
	)

	got := CollectFileEdits(lines, 0)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (%+v)", len(got), got)
	}
	if got[0].Path != "/h/repos/r/a.ts" || got[0].Verb != "edit" || got[0].Idx != 1 || got[0].Sidechain {
		t.Fatalf("first = %+v", got[0])
	}
	if got[0].Added != 1 || got[0].Removed != 1 {
		t.Fatalf("first stat = +%d -%d, want +1 -1", got[0].Added, got[0].Removed)
	}
	// A Write is all-insert, so it reads as an addition; the relative path travels with
	// the turn's cwd and is anchored by the caller, not here.
	if got[1].Path != "b.ts" || got[1].Cwd != "/h/repos/r" || got[1].Verb != "add" || got[1].Added != 2 {
		t.Fatalf("second = %+v", got[1])
	}
	if !got[1].Sidechain {
		t.Fatal("second edit happened in a subagent sidechain")
	}

	// `from` skips already-folded lines: the jsonl is append-only, so a prefix's answer
	// never changes and the caller only pays for the tail.
	tail := CollectFileEdits(lines, 2)
	if len(tail) != 1 || tail[0].Path != "b.ts" {
		t.Fatalf("tail = %+v", tail)
	}
}

// TestPlanAnswerDropsEmbeddedPlan pins the reported "the plan was approved, yet it got a
// declined badge" (2026-08-31). The CLI appends the whole approved plan to the
// ExitPlanMode tool_result ("## Approved Plan:" + Markdown, 9 KB+ in the wild). The
// Console badges the card by keyword-matching that text, so a plan whose own prose says
// 却下 (declined) / やり直し (redo) / "reject" flipped its APPROVAL to declined — and every
// poll carried a second copy of a plan the Console already holds. Only the verdict header
// survives.
func TestPlanAnswerDropsEmbeddedPlan(t *testing.T) {
	// The second header is what 2.1.352 and later write over a plan the user edited before approving.
	for _, header := range []string{"## Approved Plan:", "## Approved Plan (edited by user):"} {
		t.Run(header, func(t *testing.T) { testPlanAnswerDropsEmbeddedPlan(t, header) })
	}
}

func testPlanAnswerDropsEmbeddedPlan(t *testing.T, header string) {
	result := "User has approved your plan. You can now start coding. Start with updating your todo list if applicable\\n\\n" +
		"Your plan has been saved to: /var/lib/af/claude/plans/immutable-dazzling-babbage.md\\n" +
		"You can refer back to it if needed during implementation.\\n\\n" +
		header + "\\n# フロービルダー UI の移植\\n\\n## 非目標\\n- 前回の案は却下。途中で中止はしない。\\n"
	lines := [][]byte{
		[]byte(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{"plan":"# フロービルダー UI の移植"}}]}}`),
		[]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":"` + result + `"}]}}`),
	}
	want := "User has approved your plan. You can now start coding. Start with updating your todo list if applicable\n\n" +
		"Your plan has been saved to: /var/lib/af/claude/plans/immutable-dazzling-babbage.md\n" +
		"You can refer back to it if needed during implementation."
	// The whole-transcript map (what the Console patches onto a split-out plan card)…
	if got := CollectInteractionAnswers(lines)["p1"].Text; got != want {
		t.Errorf("interaction answer = %q, want %q", got, want)
	}
	// …and the window-local resolution inside CollectTurns.
	turns := CollectTurns(lines, 0, len(lines))
	var plan *transcript.Part
	for i := range turns {
		for pi := range turns[i].Parts {
			if turns[i].Parts[pi].Kind == "plan" {
				plan = &turns[i].Parts[pi]
			}
		}
	}
	if plan == nil {
		t.Fatalf("no plan part in %+v", turns)
	}
	if plan.Answer != want {
		t.Errorf("plan part Answer = %q, want %q", plan.Answer, want)
	}
	if strings.Contains(plan.Answer, "却下") {
		t.Errorf("approved plan's body leaked into the answer: %q", plan.Answer)
	}
}

// TestPeerMessageTurn checks that a message arriving FROM A NEIGHBOURING SESSION over claude's
// own cross-session channel (ListAgents / SendMessage) reaches the mirror, and carries the
// sender's name.
//
// The line shapes are taken from real ones (2026-08-31, docs/log/58 §58.16). The crux is that
// the INBOUND SHAPE DEPENDS ON THE RECIPIENT'S STATE: an implementation that passes only one
// of them breaks as "messages disappear only when the other side was busy", which reads as an
// unreproducible bug.
//   - recipient idle → type:"user" + isMeta:true (was falling at the isMeta gate)
//   - recipient busy → type:"attachment" queued_command + origin.kind:"peer" (was falling at
//     the human-only gate)
func TestPeerMessageTurn(t *testing.T) {
	const body = "94-freeze試走2本 完了・push済。資料側の不足を申告する。"
	const wrapper = `Another Claude session sent a message:\n<cross-session-message from=\"uds:/tmp/cc-socks/887891.sock\">\n` + body + `\n</cross-session-message>`
	origin := `"origin":{"kind":"peer","from":"uds:/tmp/cc-socks/887891.sock","verifiedPeerPid":887891,` +
		`"name":"[AF:s6bbilu] 94-freeze 試走2本（A1C14・A2C07）","body":"` + body + `"}`

	for name, ln := range map[string]string{
		"idle inbound (user + isMeta)": `{"type":"user","isMeta":true,"uuid":"f82a0f77-85ee-4f2c-9bce-b6cffb58c344",` +
			`"timestamp":"2026-08-31T11:51:22.608Z","gitBranch":"temp/spzyoht","cwd":"/w",` + origin +
			`,"message":{"role":"user","content":"` + wrapper + `"}}`,
		"busy inbound (queued_command)": `{"type":"attachment","timestamp":"2026-08-31T11:51:22.608Z","gitBranch":"temp/spzyoht","cwd":"/w",` +
			`"attachment":{"type":"queued_command","commandMode":"prompt","prompt":"` + wrapper + `",` + origin + `}}`,
	} {
		turn, ok := parseTurn([]byte(ln), 12)
		if !ok {
			t.Errorf("%s: dropped (= invisible to the user)", name)
			continue
		}
		if turn.Role != "user" || turn.Idx != 12 || turn.Branch != "temp/spzyoht" || turn.Cwd != "/w" {
			t.Errorf("%s: turn = %+v", name, turn)
		}
		// The body is origin.body: the delivery wrapper around the line is not shown to a human.
		if turn.Text != body || len(turn.Parts) != 1 || turn.Parts[0].Text != body {
			t.Errorf("%s: text = %q / parts = %+v, want %q", name, turn.Text, turn.Parts, body)
		}
		if turn.Source != transcript.SourcePeer {
			t.Errorf("%s: Source = %q, want %q", name, turn.Source, transcript.SourcePeer)
		}
		// The sender shown on the badge. Reading the session name back out of the label is
		// what lets the user match it against the rail; empty here, the mirror can only say
		// "another session" and there is no way to tell whose message it was.
		if turn.PeerFrom != "s6bbilu" {
			t.Errorf("%s: PeerFrom = %q, want %q", name, turn.PeerFrom, "s6bbilu")
		}
		// Neither an isMeta line nor an interruption can be a fork point (forkat.go's cutIndex
		// refuses them). Handing out the uuid only exposes the "branch from here" affordance,
		// which then always 400s.
		if turn.AnchorID != "" {
			t.Errorf("%s: AnchorID = %q, want empty", name, turn.AnchorID)
		}
	}

	// An old label (a session created before the name was included) and a claude launched
	// outside AF: the name cannot be read back, so only the tag is stripped and the rest is
	// shown as is. Not "" — a label the user can still recognise beats a nameless badge.
	old := `{"type":"user","isMeta":true,"origin":{"kind":"peer","name":"[AF] 旧ラベルのセッション","body":"x"},` +
		`"message":{"role":"user","content":"x"}}`
	if turn, ok := parseTurn([]byte(old), 0); !ok || turn.PeerFrom != "旧ラベルのセッション" {
		t.Errorf("old label: ok=%v PeerFrom=%q", ok, turn.PeerFrom)
	}

	// On a version that carries no body, show the wrapper as is — far better than nothing.
	nobody := `{"type":"user","isMeta":true,"origin":{"kind":"peer","name":"[AF:sabc123] t"},` +
		`"message":{"role":"user","content":"` + wrapper + `"}}`
	if turn, ok := parseTurn([]byte(nobody), 0); !ok || !strings.Contains(turn.Text, body) {
		t.Errorf("missing body: ok=%v text=%q", ok, turn.Text)
	}

	// isMeta lines that are not peer messages are still dropped — this gate was not opened wholesale.
	for name, ln := range map[string]string{
		"plain isMeta":        `{"type":"user","isMeta":true,"message":{"role":"user","content":"<local-command-stdout>…"}}`,
		"origin from a human": `{"type":"user","isMeta":true,"origin":{"kind":"human"},"message":{"role":"user","content":"x"}}`,
	} {
		if _, ok := parseTurn([]byte(ln), 0); ok {
			t.Errorf("%s: parsed as a turn, want dropped", name)
		}
	}
}

// TestAssistantPartsThinking: claude narrates a long autonomous stretch through THINKING
// blocks (the summaries the terminal prints between tool runs), which used to be dropped —
// the mirror then showed tool traces with no prose at all while the terminal was talking.
// They become their own parts, in order, but never join the turn's Text: that is the answer
// (copy, TTS, translation, title all read it) and a thinking summary is not part of it.
func TestAssistantPartsThinking(t *testing.T) {
	content := `[{"type":"thinking","thinking":"","signature":"sig"},` +
		`{"type":"thinking","thinking":"まず本番 ECR を見る。","signature":"sig"},` +
		`{"type":"text","text":"確認します。"},` +
		`{"type":"tool_use","name":"Bash","id":"t1","input":{"command":"ls"}}]`
	parts, text := assistantParts(json.RawMessage(content))
	want := []struct{ kind, text string }{
		{"thinking", "まず本番 ECR を見る。"},
		{"text", "確認します。"},
		{"tool", ""},
	}
	if len(parts) != len(want) {
		t.Fatalf("parts = %d, want %d (%+v)", len(parts), len(want), parts)
	}
	for i, w := range want {
		if parts[i].Kind != w.kind || (w.text != "" && parts[i].Text != w.text) {
			t.Errorf("part[%d] = %q/%q, want %q/%q", i, parts[i].Kind, parts[i].Text, w.kind, w.text)
		}
	}
	// A signature-only block carries nothing to read: it must not become an empty disclosure.
	if text != "確認します。" {
		t.Errorf("Text = %q, want the answer text alone", text)
	}
}

// TestCollectTurnsUsageOncePerRequest: claude writes ONE API response as several rows and
// repeats that response's final usage on every one of them, while output tokens are SUMMED
// across a turn's rows downstream (AggregateUsage / usage_fold). Emitting thinking rows
// therefore had to come with this: one usage record per requestId, kept on the newest row —
// the one that already carried it when the thinking rows were being dropped.
func TestCollectTurnsUsageOncePerRequest(t *testing.T) {
	row := func(req, block string) []byte {
		return []byte(`{"type":"assistant","requestId":"` + req + `","message":{"model":"m","content":[` + block + `],` +
			`"usage":{"input_tokens":32,"output_tokens":796,"cache_read_input_tokens":243165,"cache_creation_input_tokens":965}}}`)
	}
	lines := [][]byte{
		row("req_a", `{"type":"thinking","thinking":"考える"}`),
		row("req_a", `{"type":"text","text":"答え"}`),
		row("req_a", `{"type":"tool_use","name":"Bash","id":"t1","input":{"command":"ls"}}`),
		row("req_b", `{"type":"text","text":"次"}`),
	}
	turns := CollectTurns(lines, 0, len(lines))
	if len(turns) != 4 {
		t.Fatalf("turns = %d, want 4", len(turns))
	}
	out, in := 0, 0
	for _, tn := range turns {
		out += tn.OutTok
		in += tn.InTok + tn.CacheRead + tn.CacheCreate
	}
	if out != 2*796 {
		t.Errorf("summed OutTok = %d, want %d (one response counted once)", out, 2*796)
	}
	if in != 2*(32+243165+965) {
		t.Errorf("summed input = %d, want %d", in, 2*(32+243165+965))
	}
	// The row that keeps the numbers is the NEWEST of its response, so the context reading
	// downstream (last non-zero input/cache wins) still lands on the end of the response.
	if turns[2].OutTok != 796 || turns[0].OutTok != 0 || turns[1].OutTok != 0 {
		t.Errorf("usage kept on the wrong row: %d %d %d", turns[0].OutTok, turns[1].OutTok, turns[2].OutTok)
	}
}

// TestCollectUsageTurnsKeepsEveryTurn: a transcript past the chat view's 1 MiB text cap loses
// its oldest turns under CollectTurns, but the usage reader sees all of them, text-free, with
// the usage of each response counted once.
func TestCollectUsageTurnsKeepsEveryTurn(t *testing.T) {
	big := strings.Repeat("x", 100<<10)
	var lines [][]byte
	const n = 30 // 30 x 100 KiB of answer text: ~3 MiB, three times the cap
	for i := 0; i < n; i++ {
		lines = append(lines,
			[]byte(`{"type":"user","message":{"content":"q"}}`),
			[]byte(`{"type":"assistant","requestId":"r`+string(rune('a'+i))+`","message":{"usage":{"output_tokens":7},"content":[{"type":"text","text":"`+big+`"}]}}`),
		)
	}
	if capped := CollectTurns(lines, 0, len(lines)); len(capped) >= 2*n {
		t.Fatalf("fixture too small: the chat view kept %d of %d turns", len(capped), 2*n)
	}
	turns := CollectUsageTurns(lines)
	if len(turns) != 2*n {
		t.Fatalf("usage turns = %d, want %d", len(turns), 2*n)
	}
	out := 0
	for i, tn := range turns {
		if tn.Idx != i {
			t.Fatalf("turn %d has idx %d", i, tn.Idx)
		}
		if tn.Text != "" || tn.Parts != nil {
			t.Fatalf("turn %d kept text/parts", i)
		}
		out += tn.OutTok
	}
	if out != 7*n {
		t.Errorf("summed output tokens = %d, want %d", out, 7*n)
	}
}

// TestAssistantPartsBashCommand: a Bash call's label is its first line cut to 80 runes, which
// hides what a `bash -c` script or a long af-aws-exec line ran; the whole command rides along
// only when the label is not all of it.
func TestAssistantPartsBashCommand(t *testing.T) {
	long := "af-aws-exec --profile prod-deploy --account 123456789012 --region ap-northeast-1 -- bash -c 'aws s3 ls'"
	content := `[{"type":"tool_use","name":"Bash","id":"t1","input":{"command":"ls"}},` +
		`{"type":"tool_use","name":"Bash","id":"t2","input":{"command":"` + long + `"}},` +
		`{"type":"tool_use","name":"Bash","id":"t3","input":{"command":"cd x &&\ncat <<EOF\nhi\nEOF"}},` +
		`{"type":"tool_use","name":"Read","id":"t4","input":{"file_path":"/a/very/long/path/that/goes/on/and/on/and/on/and/on/and/on/and/on/and/on/file.txt"}}]`
	parts, _ := assistantParts(json.RawMessage(content))
	if len(parts) != 4 {
		t.Fatalf("parts = %+v", parts)
	}
	if parts[0].Command != "" {
		t.Errorf("short command repeated: %q", parts[0].Command)
	}
	if parts[1].Command != long || parts[1].Info == long {
		t.Errorf("long command: info %q command %q", parts[1].Info, parts[1].Command)
	}
	if parts[2].Command != "cd x &&\ncat <<EOF\nhi\nEOF" || parts[2].Info != "cd x &&" {
		t.Errorf("multi-line command: info %q command %q", parts[2].Info, parts[2].Command)
	}
	if parts[3].Command != "" {
		t.Errorf("a non-shell tool got a command: %q", parts[3].Command)
	}
}
