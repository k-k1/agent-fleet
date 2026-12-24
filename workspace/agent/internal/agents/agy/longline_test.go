package agy

import (
	"strconv"
	"strings"
	"testing"
)

// longContent puts a row past transcript.LineScanner's limit.
var longContent = strings.Repeat("x", 9<<20)

func longRow(index int, source, kind string) string {
	at := ""
	if index >= 0 {
		at = `"step_index": ` + strconv.Itoa(index) + `, `
	}
	return `{` + at + `"source": "` + source + `", "type": "` + kind + `", "content": "` + longContent + `"}` + "\n"
}

func TestOversizedLineKeepsLaterSteps(t *testing.T) {
	// No step_index, so the order is the count of rows.
	prompt := func(note, text string) string {
		return `{"source": "USER_EXPLICIT", "type": "USER_INPUT", "content": "<USER_SETTINGS_CHANGE>\n` + note +
			`\n</USER_SETTINGS_CHANGE>\n<USER_REQUEST>\n` + text + `\n</USER_REQUEST>"}` + "\n"
	}
	log := prompt("", "before") + longRow(-1, "MODEL", "RUN_COMMAND") + prompt(switchTo("None", "B"), "after")

	turns := parseTranscript(strings.NewReader(log), nil, nil, nil)
	// The skipped row still takes its place in the count.
	if len(turns) != 3 || turns[2].Text != "after" || turns[2].Idx != 4 {
		t.Fatalf("the prompt after an oversized line: %d turns (last %q at %d), want \"after\" at Idx 4", len(turns), turns[len(turns)-1].Text, turns[len(turns)-1].Idx)
	}
	if got := recallFrom(strings.NewReader(log), nil); got.Model != "B" {
		t.Fatalf("recall after an oversized line = %+v, want model B", got)
	}
}

// A skipped prompt must not join the answers on its two sides.
func TestOversizedPromptEndsTheTurn(t *testing.T) {
	log := `{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "A"}` + "\n" +
		longRow(2, "USER_EXPLICIT", "USER_INPUT") +
		`{"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "B"}` + "\n"
	turns := parseTranscript(strings.NewReader(log), nil, nil, nil)
	if len(turns) != 2 || turns[0].Text != "A" || turns[1].Text != "B" || turns[1].Idx != 5 {
		t.Fatalf("answers around an oversized prompt: %d turns", len(turns))
	}
}

// A skipped rewrite of a planner takes its calls with it: the older copy's must not name the result.
func TestOversizedRewriteDropsOlderToolCalls(t *testing.T) {
	log := `{"step_index": 0, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "", "tool_calls": [{"name": "call_mcp_tool", "args": {"ServerName": "mail", "ToolName": "stale_tool"}}]}` + "\n" +
		longRow(0, "MODEL", "PLANNER_RESPONSE") +
		`{"step_index": 1, "source": "MODEL", "type": "GENERIC", "content": "done"}` + "\n"
	named := func(log string) bool {
		for _, turn := range parseTranscript(strings.NewReader(log), nil, nil, nil) {
			for _, p := range turn.Parts {
				if strings.Contains(p.Tool+p.Info, "stale_tool") {
					return true
				}
			}
		}
		return false
	}
	// Control: without the rewrite the call does name the result.
	if first, rest, _ := strings.Cut(log, "\n"); !named(first + "\n" + rest[strings.Index(rest, "\n")+1:]) {
		t.Fatal("the control log does not name the tool")
	}
	if named(log) {
		t.Fatal("a replaced planner's call named the result")
	}
}

// A rewrite too long to keep still replaces the copy before it, in the mirror and in recall.
func TestOversizedRewriteReplacesOlderCopy(t *testing.T) {
	planner := func(index int, text string) string {
		return `{"step_index": ` + strconv.Itoa(index) + `, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "` + text + `"}` + "\n"
	}
	turns := parseTranscript(strings.NewReader(planner(1, "stale")+longRow(1, "MODEL", "PLANNER_RESPONSE")+planner(2, "B")), nil, nil, nil)
	if len(turns) != 1 || turns[0].Text != "B" {
		t.Fatalf("a replaced planner's text is still shown: %d turns", len(turns))
	}
	// The envelope is found behind the payload too.
	late := `{"content": "` + longContent + `", "step_index": 0, "source": "MODEL", "type": "PLANNER_RESPONSE"}` + "\n"
	old := userInput(switchTo("None", "B"), "old") + "\n"
	if got := recallFrom(strings.NewReader(old), nil); got.Model != "B" {
		t.Fatalf("control: recall = %+v", got)
	}
	if got := recallFrom(strings.NewReader(old+late), nil); got.Model != "" {
		t.Fatalf("a replaced prompt still names the model: %+v", got)
	}
}

// A planner whose tool call is what made it too long still shows its own words.
func TestOversizedToolCallKeepsPlannerText(t *testing.T) {
	log := `{"step_index": 0, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "writing it", "tool_calls": [{"name": "write", "args": {"c": "` +
		longContent + `"}}]}` + "\n"
	turns := parseTranscript(strings.NewReader(log), nil, nil, nil)
	if len(turns) != 1 || turns[0].Text != "writing it" {
		t.Fatalf("the planner's text is missing: %d turns", len(turns))
	}
}

// An empty planner whose tool call is what made it too long is still an empty planner: it takes
// nothing away from the copy before it.
func TestOversizedEmptyPlannerKeepsOlderCopy(t *testing.T) {
	huge := func(index int) string {
		return `{"step_index": ` + strconv.Itoa(index) + `, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "", "tool_calls": [{"name": "write", "args": {"c": "` +
			longContent + `"}}]}` + "\n"
	}
	older := `{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "A"}` + "\n"
	turns := parseTranscript(strings.NewReader(older+huge(1)), nil, nil, nil)
	if len(turns) != 1 || turns[0].Text != "A" {
		t.Fatalf("the older copy is gone: %d turns", len(turns))
	}
	if got := recallFrom(strings.NewReader(userInput(switchTo("None", "B"), "old")+"\n"+huge(0)), nil); got.Model != "B" {
		t.Fatalf("the prompt's setting is gone: %+v", got)
	}
}

// A later copy of a prompt that is too long to read takes neither the prompt nor its setting away.
func TestOversizedPromptRewriteKeepsReadCopy(t *testing.T) {
	// userInput writes step_index 0, which the long copy repeats.
	log := userInput(switchTo("None", "B"), "ask") + "\n" + longRow(0, "USER_EXPLICIT", "USER_INPUT") +
		`{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "content": "ok"}` + "\n"
	turns := parseTranscript(strings.NewReader(log), nil, nil, nil)
	if len(turns) != 2 || turns[0].Text != "ask" || turns[1].Text != "ok" {
		t.Fatalf("the prompt read earlier is gone: %d turns", len(turns))
	}
	if got := recallFrom(strings.NewReader(log), nil); got.Model != "B" {
		t.Fatalf("recall = %+v, want model B", got)
	}
}

// A prompt that another row has since replaced is no reason to drop a later copy of it: the copy
// takes the index back, and what follows answers it.
func TestOversizedPromptReplacesRowThatSupersededIt(t *testing.T) {
	row := func(index int, source, kind, text string) string {
		return `{"step_index": ` + strconv.Itoa(index) + `, "source": "` + source + `", "type": "` + kind + `", "content": "` + text + `"}` + "\n"
	}
	log := row(0, "USER_EXPLICIT", "USER_INPUT", "first") + row(2, "USER_EXPLICIT", "USER_INPUT", "second") +
		row(2, "MODEL", "PLANNER_RESPONSE", "A") + longRow(2, "USER_EXPLICIT", "USER_INPUT") +
		row(3, "MODEL", "PLANNER_RESPONSE", "B")
	turns := parseTranscript(strings.NewReader(log), nil, nil, nil)
	if len(turns) != 2 || turns[0].Text != "first" || turns[1].Text != "B" || turns[1].Idx != 5 {
		t.Fatalf("the replaced row is still shown: %d turns", len(turns))
	}
}
