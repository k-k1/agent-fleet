package agy

import (
	"strings"
	"testing"
)

// Rows past answerLineLimit, which the tests lower: past is what it takes to get there.
func TestLastAnswerAroundAnOverlongRow(t *testing.T) {
	const limit = 64 << 10
	defer answerLineMaxForTest(t, limit)()
	past := strings.Repeat("x", 2*limit)
	const at = "2026-11-30T10:00:00Z"

	user := func(idx int) string { return userRow(t, idx, "q", "", "") }
	answer := func(idx int, text string) string { return plannerRow{idx: idx, text: text, at: at}.row(t) }
	longTool := func(idx int) string {
		return jsonRow(t, map[string]any{"step_index": idx, "source": "MODEL", "type": "GENERIC", "status": "DONE", "content": past})
	}
	longPlanner := func(idx int, content string, calls bool) string {
		m := map[string]any{"step_index": idx, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE",
			"content": content, "created_at": at, "thinking": past}
		if calls {
			m["tool_calls"] = []any{map[string]any{"name": "write"}}
		}
		return jsonRow(t, m)
	}
	longPrompt := func(idx int) string { return userRow(t, idx, past, "", "") }
	before := []string{user(0), answer(1, "old"), user(2)}

	for _, tc := range []struct {
		name     string
		rows     []string
		inFlight bool
		want     string
		unknown  bool
	}{
		{name: "a long tool step leaves the previous answer", rows: []string{longTool(3)}, inFlight: true, want: "old"},
		{name: "a long tool step ends the text before it", rows: []string{plannerRow{idx: 3, text: "let me look"}.row(t), longTool(4)}, want: "old"},
		{name: "an answer after a long tool step", rows: []string{longTool(3), answer(4, "new")}, want: "new"},
		{name: "a long last row is not a blank line", rows: []string{answer(3, "new"), user(4), longTool(5)}, want: "new"},
		{name: "a long answer", rows: []string{longPlanner(3, past, false)}, unknown: true},
		{name: "a long planner with a short text", rows: []string{longPlanner(3, "short", false)}, unknown: true},
		{name: "a long empty planner is no answer", rows: []string{longPlanner(3, "", true)}, want: "old"},
		{name: "a long planner in a turn in flight", rows: []string{longPlanner(3, past, true)}, inFlight: true, want: "old"},
		{name: "a tool step shows the long planner was no answer", rows: []string{longPlanner(3, past, true), toolRow(t, 4, "DONE")}, want: "old"},
		{name: "a later text of the same turn", rows: []string{longPlanner(3, past, false), answer(4, "new")}, want: "new"},
		{name: "a long answer stays unknown through the next turn", rows: []string{longPlanner(3, past, false), user(4), toolRow(t, 5, "DONE")}, inFlight: true, unknown: true},
		{name: "a later turn's answer", rows: []string{longPlanner(3, past, false), user(4), answer(5, "new")}, inFlight: true, want: "new"},
		{name: "a long prompt still closes the turn", rows: []string{longPrompt(3), answer(4, "new")}, want: "new"},
		{name: "a long rewrite of the answer", rows: []string{answer(3, "new"), longPlanner(3, past, false)}, unknown: true},
	} {
		got, ok := lastAnswerOf(stepsOf(t, append(before[:len(before):len(before)], tc.rows...)...), tc.inFlight, nil)
		if ok == tc.unknown || got.Say != tc.want {
			t.Errorf("%s: got %q, known %v; want %q, known %v", tc.name, got.Say, ok, tc.want, !tc.unknown)
		}
	}

	// A long copy of a prompt takes nothing from the one read before it, its model note included.
	byLabel := map[string]string{"B": "model-b"}
	rows := []string{userRow(t, 0, "q", "None", "B"), longPrompt(0), plannerRow{idx: 1, text: "a"}.row(t)}
	if got := foldRows(t, false, byLabel, rows...); got.Model != "model-b" {
		t.Errorf("a long copy of the prompt took its model: %+v", got)
	}

	// A damaged long row is a bad row: the last one fails the read, one in the middle is skipped.
	damaged := strings.TrimSuffix(longTool(3), "}")
	if _, err := answerStepsFrom(strings.NewReader(answer(1, "old") + "\n" + damaged + "\n")); err == nil {
		t.Error("a damaged long last row did not fail the read")
	}
	if got := foldRows(t, false, nil, damaged, answer(4, "new")); got.Say != "new" {
		t.Errorf("after a damaged long row: %+v", got)
	}
}

// An unknown answer is a failed read, cached until the transcript moves, and a later answer lifts it.
func TestLastAnswerAfterAnOverlongAnswer(t *testing.T) {
	const limit = 64 << 10
	defer answerLineMaxForTest(t, limit)()
	t.Setenv("HOME", t.TempDir())
	m := answerMeta(t, "conv-1")
	rows := []string{userRow(t, 0, "q", "", ""), plannerRow{idx: 1, text: strings.Repeat("x", 2*limit), at: "2026-11-30T10:00:00Z"}.row(t)}
	write := func() {
		writeTranscript(t, "conv-1", "transcript_full.jsonl", strings.Join(rows, "\n")+"\n")
	}
	reads := 0
	answerAfterRead = func() { reads++ }
	t.Cleanup(func() { answerAfterRead = func() {} })

	write()
	for range 2 {
		if ans, ok := (agentImpl{}).LastAnswer(m, false); ok {
			t.Fatalf("an unreadable newest answer was published as %+v", ans)
		}
	}
	if reads != 1 {
		t.Fatalf("the unchanged transcript was parsed %d times", reads)
	}
	rows = append(rows, userRow(t, 2, "q2", "", ""), plannerRow{idx: 3, text: "new", at: "2026-11-30T10:05:00Z"}.row(t))
	write()
	if ans, ok := (agentImpl{}).LastAnswer(m, false); !ok || ans.Say != "new" {
		t.Fatalf("the later answer: %+v ok=%v", ans, ok)
	}
}
