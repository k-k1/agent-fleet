package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// A condensed fixture from a real transcript_full.jsonl. One conversation walks all four
// paths: unwrapping USER_INPUT, turning PLANNER_RESPONSE into body text, folding tool steps
// into parts, and skipping SYSTEM lines.
const fixtureJSONL = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\nRead marker.txt and reply with only its content.\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-07-20T03:06:00+09:00.\n</ADDITIONAL_METADATA>"}
{"step_index":1,"source":"SYSTEM","type":"CONVERSATION_HISTORY","status":"DONE"}
{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":""}
{"step_index":3,"source":"MODEL","type":"VIEW_FILE","status":"DONE","content":"Created At: 2026-07-20T03:06:11+09:00\nCompleted At: 2026-07-20T03:06:11+09:00\nFile Path: file:///tmp/x/marker.txt\nmarker-value-7291"}
{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"marker-value-7291"}
{"step_index":5,"source":"SYSTEM","type":"CHECKPOINT","status":"DONE","content":"{{ CHECKPOINT 0 }} truncated summary"}
{"step_index":6,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\nthanks\n</USER_REQUEST>"}
{"step_index":7,"source":"SYSTEM","type":"ERROR_MESSAGE","status":"DONE","content":"Created At: 2026-07-20T03:07:00+09:00\nError invalid tool call: parse problem"}
{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"done"}
`

func writeTranscript(t *testing.T, conv, name, body string) {
	t.Helper()
	logs := filepath.Join(brainDir(), conv, ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logs, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestTranscriptParsesBrainJSONL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := "/home/dev/repos/proj"
	m := session.Meta{Dir: dir, Name: "slot10", Kind: session.KindAgy}
	sids.Write(session.UUID(dir, "slot10"), "conv-1")
	writeTranscript(t, "conv-1", "transcript_full.jsonl", fixtureJSONL)

	td, ok := agentImpl{}.Transcript(m)
	if !ok {
		t.Fatal("Transcript reported unsupported")
	}
	if len(td.Turns) != 4 {
		t.Fatalf("got %d turns, want 4: %+v", len(td.Turns), td.Turns)
	}
	if td.Turns[0].Role != "user" || td.Turns[0].Text != "Read marker.txt and reply with only its content." {
		t.Fatalf("user turn not unwrapped: %+v", td.Turns[0])
	}
	a := td.Turns[1]
	if a.Role != "assistant" || a.Text != "marker-value-7291" {
		t.Fatalf("assistant turn wrong: %+v", a)
	}
	// Parts: VIEW_FILE tool (meta lines stripped) then the text.
	if len(a.Parts) != 2 || a.Parts[0].Kind != "tool" || a.Parts[0].Tool != "VIEW_FILE" {
		t.Fatalf("assistant parts wrong: %+v", a.Parts)
	}
	if got := a.Parts[0].Output; got != "File Path: file:///tmp/x/marker.txt\nmarker-value-7291" {
		t.Fatalf("tool output meta lines not stripped: %q", got)
	}
	if got := a.Parts[0].Info; got != "/tmp/x/marker.txt" {
		t.Fatalf("legacy read target = %q", got)
	}
	// Second exchange: ERROR_MESSAGE surfaces as a tool part on the assistant turn.
	b := td.Turns[3]
	if b.Role != "assistant" || len(b.Parts) != 2 || b.Parts[0].Tool != "ERROR_MESSAGE" || b.Text != "done" {
		t.Fatalf("error surfacing wrong: %+v", b)
	}
}

func TestTranscriptClassifiesRecognizableToolResults(t *testing.T) {
	const path = "/home/dev/probe-agy/probe.txt"
	const check = "Task: task-42\nStatus: RUNNING\nLog output:\nstarting"
	rows := []struct {
		body string
		tool string
		info string
	}{
		{"The command completed successfully.\n\t\t\t\tOutput:\n\t\t\t\tdone", "RUN_COMMAND", "completed successfully"},
		{"The command exited with code 7.\nOutput:\nCreated At: printed by the command\n" + check, "RUN_COMMAND", "exit code 7"},
		{"Command exited with code 0.\n\ndone", "RUN_COMMAND", "exit code 0"},
		{"Background command ID: task-42\nOutput snapshot:\nstarting", "RUN_COMMAND", "task-42 · started in background"},
		{"Tool is running as a background task with task id: task-42", "Background task", "task-42 · started in background"},
		{check, "Check task status", "task-42 · running when checked"},
		{agyReadStep, "VIEW_FILE", path},
		{agyCreateStep, "WRITE_FILE", path},
		{agyEditStep, "EDIT_FILE", path},
		{"Task: task-42\nStatus: DONE", "Check task status", "task-42 · done when checked"},
		{"Task: task-42\nStatus: looks fine", "GENERIC", ""},
		{"Tool is running as a background task with task id: ", "GENERIC", ""},
		{"Unrecognized result\n" + agyReadStep, "GENERIC", ""},
		{"", "GENERIC", ""},
	}
	f, err := os.CreateTemp(t.TempDir(), "history-*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, row := range rows {
		const timestamps = "Created At: first\nCompleted At: last\n"
		if err := enc.Encode(stepLine{Source: "MODEL", Type: "GENERIC", Content: timestamps + timestamps + row.body}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	turns := parseTranscript(f, nil, nil, nil)
	if len(turns) != 1 || len(turns[0].Parts) != len(rows) {
		t.Fatalf("unexpected parsed turns: %+v", turns)
	}
	for i, row := range rows {
		p := turns[0].Parts[i]
		if p.Tool != row.tool || p.Info != row.info || p.Command != "" || p.Output != strings.TrimSpace(row.body) {
			t.Errorf("row %d = %+v, want %q, %q, raw output and no command arguments", i, p, row.tool, row.info)
		}
		if p.Tool == "VIEW_FILE" && p.File != "" {
			t.Errorf("read tool registered a write to %q", p.File)
		}
		if p.Tool == "EDIT_FILE" && (p.File != path || len(p.Edits) != 1) {
			t.Errorf("edit tool lost its file or diff: %+v", p)
		}
	}
}

// The Console reconciles the prompt echo and merges live turns by their indexes.
func TestTranscriptAssignsIncreasingIdx(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := "/home/dev/repos/proj"
	m := session.Meta{Dir: dir, Name: "slot12", Kind: session.KindAgy}
	sids.Write(session.UUID(dir, "slot12"), "conv-idx")
	writeTranscript(t, "conv-idx", "transcript_full.jsonl", fixtureJSONL)

	td, _ := agentImpl{}.Transcript(m)
	prev := -1
	for i, turn := range td.Turns {
		if turn.Idx <= prev {
			t.Fatalf("turn %d idx=%d not greater than previous %d: %+v", i, turn.Idx, prev, td.Turns)
		}
		prev = turn.Idx
	}
}

func TestTranscriptEmptyBeforeFirstPrompt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Dir: "/d", Name: "slot11", Kind: session.KindAgy}
	td, ok := agentImpl{}.Transcript(m)
	if !ok || len(td.Turns) != 0 {
		t.Fatalf("want empty ok transcript before capture, got ok=%v %+v", ok, td.Turns)
	}
}

func TestStripCommandIndent(t *testing.T) {
	in := "The command completed successfully.\n\t\t\t\tOutput:\n\t\t\t\ttool-e2e-done\n\t\t\t\t\tkeep-own-tab"
	want := "The command completed successfully.\nOutput:\ntool-e2e-done\n\tkeep-own-tab"
	if got := stripCommandIndent(in); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestTranscriptPrefersFullOverTruncated(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := "/home/dev/repos/proj"
	m := session.Meta{Dir: dir, Name: "slot12", Kind: session.KindAgy}
	sids.Write(session.UUID(dir, "slot12"), "conv-2")
	writeTranscript(t, "conv-2", "transcript.jsonl",
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\nshort view\n</USER_REQUEST>"}`+"\n")
	writeTranscript(t, "conv-2", "transcript_full.jsonl",
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\nfull view\n</USER_REQUEST>"}`+"\n")
	td, _ := agentImpl{}.Transcript(m)
	if len(td.Turns) != 1 || td.Turns[0].Text != "full view" {
		t.Fatalf("did not prefer transcript_full.jsonl: %+v", td.Turns)
	}
}

// agy writes no model on its steps, so the mirror's per-response badge comes from the
// switch notes in the prompts and, failing those, the launch model.
func TestTranscriptStampsModelPerTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := "/home/dev/repos/proj"
	switchNote := func(from, to string) string {
		return "The user changed setting `Model Selection` from " + from + " to " + to + ". No need to comment on this change."
	}
	for _, tc := range []struct {
		name   string
		launch string
		lines  []string
		want   []string // model of each assistant turn
	}{
		{"launch model when nothing switched", "gemini-3.1-pro-high",
			[]string{userInput("", "hi"), planner, userInput("", "again"), planner},
			[]string{"gemini-3.1-pro-high", "gemini-3.1-pro-high"}},
		{"first prompt names the model", "",
			[]string{userInput(switchNote("None", "Gemini 3.8 Flash (Low)"), "hi"), planner},
			[]string{"Gemini 3.8 Flash (Low)"}},
		{"a switch relabels only later turns; its from labels earlier ones", "gemini-3.1-pro-high",
			[]string{userInput("", "hi"), planner, userInput(switchNote("Gemini 3.1 Pro (High)", "Gemini 3.6 Flash (High)"), "again"), planner},
			[]string{"Gemini 3.1 Pro (High)", "Gemini 3.6 Flash (High)"}},
		{"the sentence typed in a request is not a switch", "gemini-3.1-pro-high",
			[]string{userInput("", "explain: "+switchNote("A", "B")), planner},
			[]string{"gemini-3.1-pro-high"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slot := "slot-model-" + tc.name
			conv := "conv-model-" + tc.name
			sids.Write(session.UUID(dir, slot), conv)
			lines := make([]string, len(tc.lines))
			for i, row := range tc.lines {
				var step stepLine
				if err := json.Unmarshal([]byte(row), &step); err != nil {
					t.Fatal(err)
				}
				step.Index = &i
				indexed, err := json.Marshal(step)
				if err != nil {
					t.Fatal(err)
				}
				lines[i] = string(indexed)
			}
			writeTranscript(t, conv, "transcript_full.jsonl", strings.Join(lines, "\n")+"\n")
			td, _ := agentImpl{}.Transcript(session.Meta{Dir: dir, Name: slot, Kind: session.KindAgy, Model: tc.launch})
			var got []string
			for _, turn := range td.Turns {
				if turn.Role == "assistant" {
					got = append(got, turn.Model)
				}
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Two display names for one id must not flip the badge between polls.
func TestModelLabelFollowsCatalogOrder(t *testing.T) {
	modelsMu.Lock()
	saved := modelsList
	modelsList = []agents.ModelChoice{{ID: "m", Label: "First"}, {ID: "m", Label: "Second"}}
	modelsMu.Unlock()
	t.Cleanup(func() { modelsMu.Lock(); modelsList = saved; modelsMu.Unlock() })
	for range 20 {
		if got := modelLabel("m"); got != "First" {
			t.Fatalf("got %q, want First", got)
		}
	}
	if got := modelLabel("unknown"); got != "unknown" {
		t.Fatalf("uncatalogued id: got %q", got)
	}
}

// testdata/mcp_steps.jsonl mirrors the step shapes of a real agy 1.5.x conversation (sanitised):
// the result steps are bare GENERIC rows, and only the preceding PLANNER_RESPONSE's tool_calls
// say what produced them.
func TestTranscriptNamesMCPAndSchemaReadSteps(t *testing.T) {
	f, err := os.Open("testdata/mcp_steps.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	turns := parseTranscript(f, nil, nil, nil)
	if len(turns) != 2 {
		t.Fatalf("turns = %+v", turns)
	}
	const dir = "/home/user/.gemini/antigravity-cli/mcp/example-mail/"
	want := []struct{ tool, info, outPrefix string }{
		{"VIEW_FILE", dir + "list_labels.json", "Showing lines 1-1 of 1"},
		{"VIEW_FILE", dir + "search_threads.json", "Showing lines 1-1 of 1"},
		{"mcp__example-mail__list_labels", "", "{\n  \"labels\""},
		{"mcp__example-mail__search_threads", `{"pageSize":5,"query":"newer_than:30d"}`, "Encountered error"},
	}
	parts := turns[1].Parts
	if len(parts) != len(want)+1 {
		t.Fatalf("parts = %+v", parts)
	}
	for i, w := range want {
		p := parts[i]
		if p.Tool != w.tool || p.Info != w.info || !strings.HasPrefix(p.Output, w.outPrefix) || p.File != "" {
			t.Errorf("part %d = %+v, want tool %q info %q output %q…", i, p, w.tool, w.info, w.outPrefix)
		}
	}
}

// A call only names a result it can account for: a read_file whose result lacks the read
// template, a call of another tool, a call without a server, and a step past the call list
// all stay GENERIC.
func TestTranscriptKeepsUnprovenResultsGeneric(t *testing.T) {
	planner := func(i int, calls string) string {
		return `{"step_index":` + strconv.Itoa(i) + `,"source":"MODEL","type":"PLANNER_RESPONSE","content":"","tool_calls":` + calls + "}\n"
	}
	generic := func(i int, body string) string {
		b, _ := json.Marshal(body)
		return `{"step_index":` + strconv.Itoa(i) + `,"source":"MODEL","type":"GENERIC","content":` + string(b) + "}\n"
	}
	log := planner(1, `[{"name":"read_file","args":{"Path":"/a/b"}},{"name":"other","args":{}},{"name":"call_mcp_tool","args":{"Arguments":{},"ToolName":"x"}}]`) +
		generic(2, "plain output") + generic(3, "Showing lines 1-1 of 1\n1: x") + generic(4, "{}") + generic(5, "stray")
	turns := parseTranscript(strings.NewReader(log), nil, nil, nil)
	if len(turns) != 1 || len(turns[0].Parts) != 4 {
		t.Fatalf("turns = %+v", turns)
	}
	for i, p := range turns[0].Parts {
		if p.Tool != "GENERIC" || p.Info != "" {
			t.Errorf("part %d = %+v, want an unclassified GENERIC", i, p)
		}
	}
}

func stepRow(idx int, typ, body, extra string) string {
	b, _ := json.Marshal(body)
	idxField := ""
	if idx >= 0 {
		idxField = `"step_index":` + strconv.Itoa(idx) + ","
	}
	return `{` + idxField + `"source":"MODEL","type":"` + typ + `","content":` + string(b) + extra + "}\n"
}

const twoMCPCalls = `,"tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"s","ToolName":"a","Arguments":{}}},{"name":"call_mcp_tool","args":{"ServerName":"s","ToolName":"b","Arguments":{}}}]`

func toolNames(turns []transcript.Turn) []string {
	var out []string
	for _, tn := range turns {
		for _, p := range tn.Parts {
			if p.Kind == "tool" {
				out = append(out, p.Tool)
			}
		}
	}
	return out
}

// Results are named only when exactly one tool step per call follows the planner with
// nothing in between; every other shape stays GENERIC.
func TestTranscriptNamesResultsOnlyWhenAttributable(t *testing.T) {
	two := twoMCPCalls
	cases := []struct {
		name  string
		log   string
		users []int
		want  []string
	}{
		{"both results present", stepRow(10, "PLANNER_RESPONSE", "", two) + stepRow(11, "GENERIC", "x", "") + stepRow(12, "GENERIC", "y", ""),
			nil, []string{"mcp__s__a", "mcp__s__b"}},
		// A was rejected and left no result: B's result closes up under #11 and must not read as A.
		{"one result for two calls", stepRow(10, "PLANNER_RESPONSE", "", two) + stepRow(11, "GENERIC", "y", ""),
			nil, []string{"GENERIC"}},
		// A prompt recorded only in the DB sits at #11; #12 belongs to the next turn.
		{"DB-only prompt after the planner", stepRow(10, "PLANNER_RESPONSE", "", two) + stepRow(12, "GENERIC", "z", ""),
			[]int{11}, []string{"GENERIC"}},
		{"DB prompt between the results", stepRow(10, "PLANNER_RESPONSE", "", two) + stepRow(11, "GENERIC", "x", "") + stepRow(13, "GENERIC", "z", ""),
			[]int{12}, []string{"GENERIC", "GENERIC"}},
		// An old planner rewritten after a newer prompt and planner keeps its own results only.
		{"late rewrite of an old planner", stepRow(10, "PLANNER_RESPONSE", "", two) + stepRow(11, "GENERIC", "x", "") + stepRow(12, "GENERIC", "y", "") +
			`{"step_index":13,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"hi"}` + "\n" + stepRow(14, "GENERIC", "w", "") +
			stepRow(10, "PLANNER_RESPONSE", "", two),
			nil, []string{"mcp__s__a", "mcp__s__b", "GENERIC"}},
		{"synthetic indexes", stepRow(-1, "PLANNER_RESPONSE", "", two) + stepRow(-1, "GENERIC", "x", "") + stepRow(-1, "GENERIC", "y", ""),
			nil, []string{"GENERIC", "GENERIC"}},
	}
	for _, c := range cases {
		turns := parseTranscript(strings.NewReader(c.log), c.users, nil, nil)
		if got := toolNames(turns); !slices.Equal(got, c.want) {
			t.Errorf("%s: tools = %v, want %v", c.name, got, c.want)
		}
	}
}

// A tool_calls value that is not a list, or holds a malformed element, costs only the
// naming: the planner's text and the turn index survive.
func TestTranscriptSurvivesMalformedToolCalls(t *testing.T) {
	for _, extra := range []string{`,"tool_calls":{"name":"x"}`, `,"tool_calls":[{"name":7}]`, `,"tool_calls":"x"`} {
		turns := parseTranscript(strings.NewReader(stepRow(4, "PLANNER_RESPONSE", "answer text", extra)+stepRow(5, "GENERIC", "out", "")), nil, nil, nil)
		if len(turns) != 1 || turns[0].Text != "answer text" || turns[0].Idx != 9 || len(turns[0].Parts) != 2 {
			t.Errorf("%s: turns = %+v", extra, turns)
		}
		if got := toolNames(turns); !slices.Equal(got, []string{"GENERIC"}) {
			t.Errorf("%s: tools = %v", extra, got)
		}
	}
}

// An overwrite of one step index, in either direction, ends the older copy's say: the
// planner's calls and the result list follow the same last observation per index.
func TestTranscriptNamingFollowsTheFinalCopyOfEachIndex(t *testing.T) {
	one := `,"tool_calls":[{"name":"call_mcp_tool","args":{"ServerName":"s","ToolName":"a","Arguments":{}}}]`
	cases := []struct {
		name, log string
		want      []string
	}{
		{"planner overwritten by a result", stepRow(10, "PLANNER_RESPONSE", "", one) + stepRow(10, "GENERIC", "x", "") + stepRow(11, "GENERIC", "y", ""),
			[]string{"GENERIC", "GENERIC"}},
		{"result overwritten by an empty planner", stepRow(11, "GENERIC", "old", "") + stepRow(10, "PLANNER_RESPONSE", "", one) + stepRow(11, "PLANNER_RESPONSE", "", ""),
			[]string{"GENERIC"}},
		{"control: no overwrite", stepRow(10, "PLANNER_RESPONSE", "", one) + stepRow(11, "GENERIC", "y", ""),
			[]string{"mcp__s__a"}},
	}
	for _, c := range cases {
		if got := toolNames(parseTranscript(strings.NewReader(c.log), nil, nil, nil)); !slices.Equal(got, c.want) {
			t.Errorf("%s: tools = %v, want %v", c.name, got, c.want)
		}
	}
}

// wakeJSONL is the shape of a run that waited on a background task (#7247): the model says it
// waits, the finished task wakes it with a SYSTEM_MESSAGE and it writes its answer.
const wakeJSONL = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\nsleep, then report\n</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"","tool_calls":[{"name":"run_command","args":{"CommandLine":"sleep 75"}}]}
{"step_index":2,"source":"MODEL","type":"RUN_COMMAND","status":"DONE","content":"Tool is running as a background task"}
{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Waiting for sleep 75 to complete."}
{"step_index":4,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"background task finished"}
{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Done: slept."}
`

func TestTranscriptStartsANewTurnAtAWake(t *testing.T) {
	const (
		prompt = `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"<USER_REQUEST>\ngo\n</USER_REQUEST>"}` + "\n"
		text   = `{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":%q}` + "\n"
		wake   = `{"step_index":%d,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"background task finished"}` + "\n"
	)
	type turn struct {
		idx  int
		text string
	}
	for _, tc := range []struct {
		name string
		log  string
		want []turn // after the prompt's turn
	}{
		{"answer after the wake", wakeJSONL, []turn{{1, "Waiting for sleep 75 to complete."}, {9, "Done: slept."}}},
		{"notice the model never answered", prompt + fmt.Sprintf(text, 1, "Waiting.") + fmt.Sprintf(wake, 2), []turn{{1, "Waiting."}}},
		{"wake before the model wrote", prompt + fmt.Sprintf(wake, 1) + fmt.Sprintf(text, 2, "Done: x"), []turn{{1, "Done: x"}}},
		{"two wakes", prompt + fmt.Sprintf(text, 1, "a") + fmt.Sprintf(wake, 2) + fmt.Sprintf(wake, 3) + fmt.Sprintf(text, 4, "b") + fmt.Sprintf(wake, 5) + fmt.Sprintf(text, 6, "c"),
			[]turn{{1, "a"}, {5, "b"}, {11, "c"}}},
		{"next prompt anchors by itself again", prompt + fmt.Sprintf(text, 1, "a") + fmt.Sprintf(wake, 2) + fmt.Sprintf(text, 3, "b") +
			strings.Replace(prompt, `"step_index":0`, `"step_index":4`, 1) + fmt.Sprintf(text, 5, "c"),
			[]turn{{1, "a"}, {5, "b"}, {8, ""}, {9, "c"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []turn
			for i, tr := range parseTranscript(strings.NewReader(tc.log), nil, nil, nil) {
				if i == 0 {
					continue
				}
				text := tr.Text
				if tr.Role == "user" {
					text = ""
				}
				got = append(got, turn{tr.Idx, text})
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("turns = %+v, want %+v", got, tc.want)
			}
		})
	}
}
