package copilot

// testdata/subagent_events.jsonl is a capture of copilot 1.0.129, trimmed to the fields the
// readers use: one prompt that ran a sync subagent and then a background one, whose events
// interleave with the parent's turns. Both subagents used tools.

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

func subagentLines(t *testing.T) [][]byte {
	t.Helper()
	b, err := os.ReadFile("testdata/subagent_events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Split(bytes.TrimRight(b, "\n"), []byte("\n"))
}

func TestSubagentEventsStayOutOfTheTranscript(t *testing.T) {
	turns := parseEvents("testdata/subagent_events.jsonl")

	var users, tools, texts []string
	outTok, lastIdx := 0, 0
	for _, turn := range turns {
		if turn.Idx <= lastIdx {
			t.Errorf("idx %d after %d", turn.Idx, lastIdx)
		}
		lastIdx = turn.Idx
		outTok += turn.OutTok
		if turn.Role == "user" {
			users = append(users, turn.Text)
			continue
		}
		if turn.Model != "gpt-6-luna" {
			t.Errorf("turn %d model = %q, want the parent's", turn.Idx, turn.Model)
		}
		for _, p := range turn.Parts {
			switch p.Kind {
			case "text":
				texts = append(texts, p.Text)
			case "tool":
				tools = append(tools, p.Tool+":"+p.Info)
			}
		}
	}
	if len(users) != 1 || !strings.HasPrefix(users[0], "Do exactly this") {
		t.Errorf("member turns = %q, want the one prompt", users)
	}
	if got := strings.Join(texts, "|"); got != "PARENT-DONE" {
		t.Errorf("answer = %q, want only the parent's", got)
	}
	want := []string{
		"task:Run first requested subagent", "task:Run second requested subagent",
		"bash:Run requested parent shell command", "read_agent:",
	}
	if strings.Join(tools, "|") != strings.Join(want, "|") {
		t.Errorf("tools = %q, want %q", tools, want)
	}
	// The CLI's own end-of-run figure for this capture: 490 output tokens, subagents included.
	if outTok != 490 {
		t.Errorf("output tokens = %d, want 490", outTok)
	}
}

// What a subagent changed or drew is still the session's, so it stays on the parent's turn.
func TestSubagentEditsAndPicturesStay(t *testing.T) {
	const events = `{"type":"user.message","data":{"content":"go"}}
{"type":"assistant.turn_start","data":{"turnId":"0","model":"parent"}}
{"type":"tool.execution_start","data":{"toolCallId":"p1","toolName":"task","arguments":{"description":"delegate"}}}
{"type":"tool.execution_start","agentId":"a1","data":{"toolCallId":"s1","toolName":"edit","model":"child","arguments":{"path":"/w/a.go","old_str":"x","new_str":"y"}}}
{"type":"tool.execution_start","agentId":"a1","data":{"toolCallId":"s2","toolName":"af-generate_image","arguments":{"prompt":"a cat"}}}
{"type":"tool.execution_start","agentId":"a1","data":{"toolCallId":"s3","toolName":"view","arguments":{"path":"/w/a.go"}}}
{"type":"tool.execution_complete","agentId":"a1","data":{"toolCallId":"s1","success":true,"result":{"content":"edited"}}}
{"type":"tool.execution_complete","agentId":"a1","data":{"toolCallId":"s2","success":true,"result":{"content":"{\"files\":[{\"path\":\"/g/image-1.png\"}]}"}}}
{"type":"tool.execution_complete","agentId":"a1","data":{"toolCallId":"s3","success":true,"result":{"content":"y"}}}
{"type":"tool.execution_complete","data":{"toolCallId":"p1","success":true,"result":{"content":"done"}}}
{"type":"assistant.turn_end","data":{"turnId":"0"}}
`
	turns := parseEvents(writeFixture(t, events))
	if len(turns) != 2 {
		t.Fatalf("turns = %+v, want the prompt and one answer", turns)
	}
	parts := turns[1].Parts
	if len(parts) != 4 {
		t.Fatalf("parts = %+v, want task, edit, picture trace, card", parts)
	}
	if parts[0].Tool != "task" || parts[0].Output != "done" {
		t.Errorf("parts[0] = %+v", parts[0])
	}
	if parts[1].File != "/w/a.go" || parts[1].Output != "edited" || len(parts[1].Edits) != 1 {
		t.Errorf("parts[1] = %+v, want the subagent's edit", parts[1])
	}
	if parts[2].Tool != "af-generate_image" || parts[3].Kind != "userfile" {
		t.Errorf("parts[2:] = %+v, want the picture", parts[2:])
	}
	if turns[1].Model != "parent" {
		t.Errorf("model = %q, want the parent's", turns[1].Model)
	}
	if got := transcript.FileEditsInTurn(turns[1]); len(got) != 1 {
		t.Errorf("file edits = %+v", got)
	}
}

// A background subagent can edit while no parent turn is open; the row it opens takes no
// model from the subagent.
func TestSubagentEditBetweenParentTurns(t *testing.T) {
	const events = `{"type":"user.message","data":{"content":"go"}}
{"type":"tool.execution_start","agentId":"a1","data":{"toolCallId":"s1","toolName":"edit","model":"child","arguments":{"path":"/w/a.go","old_str":"x","new_str":"y"}}}
`
	turns := parseEvents(writeFixture(t, events))
	if len(turns) != 2 || turns[1].Parts[0].File != "/w/a.go" || turns[1].Model != "" {
		t.Errorf("turns = %+v, want the edit on a row with no model", turns)
	}
}

func TestSubagentErrorIsNoTurnEnd(t *testing.T) {
	if turnEnd([]byte(`{"type":"session.error","agentId":"a1","data":{"message":"boom"}}`)) {
		t.Error("a subagent's error ended the turn")
	}
	if !turnEnd([]byte(`{"type":"session.error","data":{"message":"boom"}}`)) {
		t.Error("the session's own error no longer ends the turn")
	}
}

// A background subagent can report after the parent's last turn. Its tokens still count, on a
// row the chat hides, and the rows already served stay as they were.
func TestSubagentTokensAfterTheLastParentTurn(t *testing.T) {
	const parent = `{"type":"user.message","data":{"content":"go"}}
{"type":"assistant.turn_start","data":{"turnId":"0"}}
{"type":"assistant.message","data":{"content":"started","outputTokens":5}}
{"type":"assistant.turn_end","data":{"turnId":"0"}}
`
	const late = `{"type":"assistant.turn_start","agentId":"a1","data":{}}
{"type":"assistant.message","agentId":"a1","data":{"content":"late","model":"child","outputTokens":10}}
{"type":"assistant.turn_end","agentId":"a1","data":{}}
`
	before := parseEvents(writeFixture(t, parent))
	turns := parseEvents(writeFixture(t, parent+late))
	if len(turns) != len(before)+1 || turns[1].OutTok != before[1].OutTok {
		t.Fatalf("turns = %+v, want one row more and the answer untouched", turns)
	}
	got := turns[2]
	if !got.Sidechain || got.OutTok != 10 || got.Model != "child" || got.Text != "" || got.Parts == nil || len(got.Parts) != 0 {
		t.Errorf("row = %+v, want a sidechain row holding only the tokens", got)
	}
}

// A picture drawn while no parent turn is open opens a row for its card.
func TestSubagentPictureBetweenParentTurns(t *testing.T) {
	const events = `{"type":"user.message","data":{"content":"go"}}
{"type":"tool.execution_start","agentId":"a1","data":{"toolCallId":"s1","toolName":"af-generate_image","arguments":{}}}
{"type":"tool.execution_complete","agentId":"a1","data":{"toolCallId":"s1","success":true,"result":{"content":"{\"files\":[{\"path\":\"/g/image-1.png\"}]}"}}}
`
	turns := parseEvents(writeFixture(t, events))
	if len(turns) != 2 || len(turns[1].Parts) != 2 || turns[1].Parts[1].Kind != "userfile" || turns[1].Idx <= turns[0].Idx {
		t.Errorf("turns = %+v, want the trace and the card", turns)
	}
}

func TestSubagentPromptAndSettingsAreNotTheSessions(t *testing.T) {
	line := []byte(`{"type":"user.message","agentId":"a1","timestamp":"2026-01-02T00:00:00Z","data":{"content":"go"}}`)
	if userMessageHolds(line, time.Time{}, "go") {
		t.Error("a subagent's prompt counted as the typed one")
	}
	if !userMessageHolds(bytes.Replace(line, []byte(`"agentId":"a1",`), nil, 1), time.Time{}, "go") {
		t.Fatal("the session's own prompt is no longer seen")
	}
	got := recallFrom(strings.NewReader(`{"type":"session.start","data":{"selectedModel":"parent"}}
{"type":"session.model_change","agentId":"a1","data":{"newModel":"child"}}
`))
	if got.Model != "parent" {
		t.Errorf("recalled model = %q, want the session's", got.Model)
	}
}

// A subagent's turn_end used to close the parent's open turn (the capture has that
// interleaving), which reads idle in the middle of it.
func TestSubagentEventsDoNotEndTheParentTurn(t *testing.T) {
	lines := subagentLines(t)
	var parentOpen []byte
	checked := 0
	for i, ln := range lines {
		if isSubagentLine(ln) {
			if parentOpen != nil && bytes.Contains(ln, []byte(`"assistant.turn_end"`)) {
				st, _ := classifyDetail(bytes.NewReader(bytes.Join(lines[:i+1], []byte("\n"))))
				if st != "working" {
					t.Errorf("after line %d (subagent turn_end inside a parent turn): %q", i+1, st)
				}
				checked++
			}
			if turnEnd(ln) || typeIs("user.message")(ln) {
				t.Errorf("line %d: a subagent's event counts as the parent's: %s", i+1, ln)
			}
			continue
		}
		switch {
		case bytes.Contains(ln, []byte(`"type":"assistant.turn_start"`)):
			parentOpen = ln
		case bytes.Contains(ln, []byte(`"type":"assistant.turn_end"`)):
			parentOpen = nil
		}
	}
	if checked == 0 {
		t.Fatal("the capture no longer has a subagent turn_end inside a parent turn")
	}
	if st, _ := classifyDetail(bytes.NewReader(bytes.Join(lines, []byte("\n")))); st != "idle" {
		t.Errorf("end of capture: %q", st)
	}
}

func TestSubagentRunningAfterTheParentTurn(t *testing.T) {
	const (
		prompt = `{"type":"user.message","data":{}}` + "\n"
		ended  = prompt + `{"type":"assistant.turn_start","data":{}}` + "\n" + `{"type":"assistant.turn_end","data":{}}` + "\n"
		sub    = ended + `{"type":"assistant.turn_start","agentId":"a1","data":{}}` + "\n"
	)
	for name, c := range map[string]struct{ events, want string }{
		"running":         {sub, "working"},
		"turn end":        {sub + `{"type":"assistant.turn_end","agentId":"a1","data":{}}`, "idle"},
		"failed":          {sub + `{"type":"subagent.failed","agentId":"a1","data":{}}`, "idle"},
		"completed":       {sub + `{"type":"subagent.completed","agentId":"a1","data":{}}`, "idle"},
		"aborted":         {sub + `{"type":"abort","agentId":"a1","data":{}}`, "idle"},
		"shutdown":        {sub + `{"type":"session.shutdown","data":{}}`, "idle"},
		"resumed":         {sub + `{"type":"session.resume","data":{}}`, "idle"},
		"next turn":       {sub + prompt + `{"type":"assistant.turn_end","data":{}}`, "idle"},
		"root error":      {sub + `{"type":"session.error","data":{"message":"boom"}}`, "idle"},
		"own error":       {prompt + `{"type":"session.error","agentId":"a1","data":{"message":"boom"}}`, "working"},
		"sub error":       {sub + `{"type":"session.error","agentId":"a1","data":{"message":"boom"}}`, "idle"},
		"retried":         {sub + `{"type":"session.error","agentId":"a1","data":{"message":"boom"}}` + "\n" + `{"type":"assistant.message","agentId":"a1","data":{}}`, "working"},
		"other's error":   {sub + `{"type":"session.error","agentId":"a2","data":{"message":"boom"}}`, "working"},
		"fallback notice": {sub + `{"type":"session.error","agentId":"a1","data":{"message":"Model \"x\" from --model flag is not available. Using \"auto\" instead."}}`, "working"},
		"asks":            {ended + `{"type":"permission.requested","agentId":"a1","data":{"requestId":"r1"}}`, "question"},
		"answered": {ended + `{"type":"permission.requested","agentId":"a1","data":{"requestId":"r1"}}` + "\n" +
			`{"type":"permission.completed","agentId":"a1","data":{"requestId":"r1"}}`, "idle"},
	} {
		if st, _ := classifyDetail(strings.NewReader(c.events)); st != c.want {
			t.Errorf("%s: %q, want %q", name, st, c.want)
		}
	}
}

func TestSubagentOutputDoesNotClearTheTurnFailure(t *testing.T) {
	const events = `{"type":"user.message","data":{}}
{"type":"session.error","data":{"message":"quota exceeded"}}
{"type":"user.message","agentId":"a1","data":{}}
{"type":"assistant.message","agentId":"a1","data":{"content":"x"}}
{"type":"assistant.turn_end","agentId":"a1","data":{}}
{"type":"session.error","agentId":"a1","data":{"message":"the subagent's own"}}
`
	f, err := os.Open(writeFixture(t, events))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, userResets := range []bool{false, true} {
		if got := failureFrom(f, 0, userResets); got != "quota exceeded" {
			t.Errorf("userResets=%v: failure = %q", userResets, got)
		}
	}
}

// A subagent's prompt sits inside the parent's turn: cutting there would branch with half an
// exchange.
func TestSubagentPromptIsNoForkPoint(t *testing.T) {
	const events = `{"type":"user.message","id":"m1","data":{}}
{"type":"user.message","id":"s1","agentId":"a1","data":{}}
{"type":"assistant.turn_end","data":{}}
{"type":"user.message","id":"m2","data":{}}
`
	lines := bytes.Split([]byte(strings.TrimRight(events, "\n")), []byte("\n"))
	if next, err := nextPromptID(lines, "m1"); err != nil || next != "m2" {
		t.Errorf("next prompt after m1 = %q, %v, want m2", next, err)
	}
	if _, err := cutIndexAt(lines, "s1"); err == nil {
		t.Error("cut at a subagent's prompt was accepted")
	}
	if hasUserMessage(lines[1:2]) {
		t.Error("a subagent's prompt counted as an exchange")
	}
}
