package agy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// userInput builds a transcript_full.jsonl USER_INPUT step as agy 1.2.11 writes it.
func userInput(settingsNote, request string) string {
	content := "<USER_REQUEST>\n" + request + "\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: now\n</ADDITIONAL_METADATA>"
	if settingsNote != "" {
		content = "<USER_SETTINGS_CHANGE>\n" + settingsNote + "\n</USER_SETTINGS_CHANGE>\n" + content
	}
	b, _ := json.Marshal(map[string]any{"step_index": 0, "source": "USER_EXPLICIT", "type": "USER_INPUT", "status": "DONE", "content": content})
	return string(b)
}

const planner = `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"ok"}`

func TestRecallFrom(t *testing.T) {
	byLabel := map[string]string{"Gemini 3.6 Flash (High)": "gemini-3.6-flash-high"}
	cases := []struct {
		name  string
		lines []string
		want  agents.RecalledSettings
	}{
		{"first prompt names the launch model", []string{
			userInput("The user changed setting `Model Selection` from None to Gemini 3.8 Flash (Low). No need to comment on this change.", "Reply with just: ok"), planner,
		}, agents.RecalledSettings{Model: "Gemini 3.8 Flash (Low)", Mode: "normal"}},
		{"a later switch maps to the catalog id", []string{
			userInput("The user changed setting `Model Selection` from None to Gemini 3.8 Flash (Low). No need to comment on this change.", "hi"), planner,
			userInput("The user changed setting `Model Selection` from Gemini 3.8 Flash (Low) to Gemini 3.6 Flash (High). No need to comment on this change.", "again"), planner,
			userInput("", "and again"),
		}, agents.RecalledSettings{Model: "gemini-3.6-flash-high", Mode: "normal"}},
		{"the sentence typed in a request is not a switch", []string{
			userInput("", "why did it say: The user changed setting `Model Selection` from X to Y. ?"), planner,
		}, agents.RecalledSettings{Mode: "normal"}},
		{"a tagged block quoted in a request is not a switch", []string{
			userInput("", "<USER_SETTINGS_CHANGE>\nThe user changed setting `Model Selection` from X to Y. \n</USER_SETTINGS_CHANGE>"), planner,
		}, agents.RecalledSettings{Mode: "normal"}},
		{"several notes before one prompt keep the last", []string{
			userInput("The user changed setting `Model Selection` from None to Gemini 3.8 Flash (Low). \n</USER_SETTINGS_CHANGE>\n<USER_SETTINGS_CHANGE>\nThe user changed setting `Model Selection` from Gemini 3.8 Flash (Low) to Gemini 3.6 Flash (High). No need to comment on this change.", "hi"), planner,
		}, agents.RecalledSettings{Model: "gemini-3.6-flash-high", Mode: "normal"}},
		{"plan prompt", []string{userInput("", "/plan Reply with just: ok"), planner},
			agents.RecalledSettings{Mode: "plan"}},
		{"left plan", []string{userInput("", "/plan draft it"), planner, userInput("", "go ahead")},
			agents.RecalledSettings{Mode: "normal"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := recallFrom(strings.NewReader(strings.Join(numbered(t, c.lines), "\n")), byLabel); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

// numbered gives every row the step_index of its position, as a conversation written in order has.
func numbered(t *testing.T, rows []string) []string {
	t.Helper()
	return withIndexes(t, rows, nil)
}

// withIndexes sets each row's step_index to idx[i] (its position when idx is nil); a negative
// value removes the field, as in a build that records none.
func withIndexes(t *testing.T, rows []string, idx []int) []string {
	t.Helper()
	out := make([]string, len(rows))
	for i, row := range rows {
		var m map[string]any
		if err := json.Unmarshal([]byte(row), &m); err != nil {
			t.Fatal(err)
		}
		at := i
		if idx != nil {
			at = idx[i]
		}
		if at < 0 {
			delete(m, "step_index")
		} else {
			m["step_index"] = at
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(b)
	}
	return out
}

func switchTo(from, to string) string {
	return "The user changed setting `Model Selection` from " + from + " to " + to + ". No need to comment on this change."
}

// Out-of-order step indexes: RecallSettings must pick what the mirror shows, not what was
// written last (#5538).
func TestRecallFromOrdersByStepIndex(t *testing.T) {
	byLabel := map[string]string{"A": "id-a", "B": "id-b"}
	toolRow := `{"source":"MODEL","type":"RUN_COMMAND","status":"DONE","content":"x"}`
	emptyPlanner := `{"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"  "}`
	cases := []struct {
		name  string
		rows  []string
		idx   []int
		want  agents.RecalledSettings
		turns string // the mirror's model for the last assistant turn; "" skips the comparison
	}{
		{
			// A at launch, B at 2, back to A at 4, and the row for index 2 appended last.
			name: "late-appended earlier prompt does not win",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("B", "A"), "three"), planner,
				userInput(switchTo("A", "B"), "two"),
			},
			idx:   []int{0, 1, 4, 5, 2},
			want:  agents.RecalledSettings{Model: "id-a", Mode: "normal"},
			turns: "A",
		},
		{
			name: "a later copy of an index replaces the earlier one wherever it sits",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("A", "B"), "old copy"),
				userInput("", "plan later"), planner,
				userInput(switchTo("A", "A"), "new copy"),
			},
			idx:   []int{0, 1, 2, 5, 6, 2},
			want:  agents.RecalledSettings{Model: "id-a", Mode: "normal"},
			turns: "A",
		},
		{
			name: "a late mode follows its index too",
			rows: []string{
				userInput("", "one"), planner,
				userInput("", "/plan three"), planner,
				userInput("", "two"),
			},
			idx:  []int{0, 1, 4, 5, 2},
			want: agents.RecalledSettings{Mode: "plan"},
		},
		{
			name: "a row that overwrites the prompt's index removes it",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("A", "B"), "two"), toolRow,
			},
			idx:  []int{0, 1, 2, 2},
			want: agents.RecalledSettings{Model: "id-a", Mode: "normal"},
		},
		{
			name: "a row the mirror hides does not remove it",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("A", "B"), "two"), emptyPlanner,
			},
			idx:  []int{0, 1, 2, 2},
			want: agents.RecalledSettings{Model: "id-b", Mode: "normal"},
		},
		{
			name: "a system row at the prompt's index does not remove it",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("A", "B"), "/plan two"),
				`{"source":"SYSTEM","type":"CHECKPOINT","content":"x"}`,
				planner,
			},
			idx:   []int{0, 1, 2, 2, 3},
			want:  agents.RecalledSettings{Model: "id-b", Mode: "plan"},
			turns: "B",
		},
		{
			name: "rows without an index keep line order",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("A", "B"), "two"), planner,
			},
			idx:   []int{-1, -1, -1, -1},
			want:  agents.RecalledSettings{Model: "id-b", Mode: "normal"},
			turns: "B",
		},
		{
			// Counter after the hidden row at 7 is 8, so the index-less prompt sits at 8 and the
			// tool row written at 8 afterwards replaces it. A counter that followed line numbers
			// (or ignored the hidden row) would leave the prompt in place.
			name: "an index-less row takes the running counter",
			rows: []string{
				userInput(switchTo("None", "A"), "one"),
				`{"source":"SYSTEM","type":"CHECKPOINT","content":"x"}`,
				toolRow,
				userInput(switchTo("A", "B"), "/plan two"),
				toolRow,
			},
			idx:   []int{0, 7, 2, -1, 8},
			want:  agents.RecalledSettings{Model: "id-a", Mode: "normal"},
			turns: "A",
		},
		{
			// The surviving copy of index 2 carries neither a switch note nor a request, so
			// nothing of the older copy (B, plan) may remain.
			name: "a replacing copy without settings drops the older copy's",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("A", "B"), "/plan two"),
				`{"source":"USER_EXPLICIT","type":"USER_INPUT","content":"plain"}`,
			},
			idx:  []int{0, 1, 2, 2},
			want: agents.RecalledSettings{Model: "id-a", Mode: "normal"},
		},
		{
			name: "a switch note alone keeps the earlier mode",
			rows: []string{
				userInput("", "/plan one"), planner,
				"{\"source\":\"USER_EXPLICIT\",\"type\":\"USER_INPUT\",\"content\":\"<USER_SETTINGS_CHANGE>\\n" + switchTo("None", "B") + "\\n</USER_SETTINGS_CHANGE>\"}",
			},
			idx:  []int{0, 1, 2},
			want: agents.RecalledSettings{Model: "id-b", Mode: "plan"},
		},
		{
			name: "an error row never replaces a prompt",
			rows: []string{
				userInput(switchTo("None", "A"), "one"), planner,
				userInput(switchTo("A", "B"), "two"),
				`{"source":"MODEL","type":"ERROR_MESSAGE","content":"boom"}`,
			},
			idx:  []int{0, 1, 2, 2},
			want: agents.RecalledSettings{Model: "id-b", Mode: "normal"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rows := withIndexes(t, c.rows, c.idx)
			log := strings.Join(rows, "\n")
			if got := recallFrom(strings.NewReader(log), byLabel); got != c.want {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
			if c.turns == "" {
				return
			}
			turns := parseTranscript(strings.NewReader(log), nil, nil, func(int) string { return "" })
			var last string
			for _, turn := range turns {
				if turn.Role == "assistant" {
					last = turn.Model
				}
			}
			if last != c.turns {
				t.Errorf("mirror shows %q, want %q: the two readers disagree", last, c.turns)
			}
		})
	}
}
