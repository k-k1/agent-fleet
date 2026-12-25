package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// claude 2.1.351 records an ExitPlanMode call made in the same turn as the Write of its plan file
// with an empty input: the file did not exist yet. The plan is only in the result record's
// toolUseResult, which is what the reader must fall back to (#6520).
const (
	planResultCall   = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{}}]}}`
	planResultAnswer = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan. You can now start coding.\n\n## Approved Plan:\n# The plan\n- one"}]},` +
		`"toolUseResult":{"plan":"# The plan\n- one","isAgent":false,"filePath":"/var/lib/af/claude/plans/x.md"}}`
)

func planPartOf(t *testing.T, turns []transcript.Turn) transcript.Part {
	t.Helper()
	for _, tn := range turns {
		for _, p := range tn.Parts {
			if p.Kind == "plan" {
				return p
			}
		}
	}
	t.Fatalf("no plan part in %+v", turns)
	return transcript.Part{}
}

func TestPlanFromToolUseResultWhenInputIsEmpty(t *testing.T) {
	lines := [][]byte{[]byte(planResultCall), []byte(planResultAnswer)}
	p := planPartOf(t, CollectTurns(lines, 0, len(lines)))
	if p.Plan != "# The plan\n- one" || p.QID != "p1" {
		t.Errorf("plan part = %+v, want the result's plan under the call's id", p)
	}
	if !strings.HasPrefix(p.Answer, "User has approved your plan.") || strings.Contains(p.Answer, "# The plan") {
		t.Errorf("answer = %q, want the verdict head without the plan body", p.Answer)
	}
	if v := PlanVerdict(p.Answer, p.Errored); v != PlanApproved {
		t.Errorf("verdict = %q, want approved", v)
	}
}

// A call with no plan and no result is the tool line it used to be for every reader but the live
// /messages one, which settles it against the whole file (SettleBodilessPlans) and asks for it to
// be kept open.
func TestPlanWithoutInputOrResultIsAToolLine(t *testing.T) {
	lines := [][]byte{[]byte(planResultCall)}
	for _, tn := range CollectTurns(lines, 0, len(lines)) {
		for _, p := range tn.Parts {
			if p.Kind == "plan" {
				t.Fatalf("an undecided call with no plan is a plan block: %+v", p)
			}
		}
	}
	turns := CollectAllTurns(lines)
	if len(turns) != 1 || len(turns[0].Parts) != 1 || turns[0].Parts[0].Kind != "tool" ||
		turns[0].Parts[0].Tool != "ExitPlanMode" || turns[0].Parts[0].CallID != "p1" {
		t.Errorf("turns = %+v, want the ExitPlanMode tool line", turns)
	}
}

// The approval result repeats the plan under its header, which is where a record with no structured
// plan keeps it. Reading it keeps the body in a full export.
func TestPlanFromTheApprovalTextWhenNoStructuredPlan(t *testing.T) {
	answer := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan.\n\n## Approved Plan:\n# The plan\n- one"}]}}`
	lines := [][]byte{[]byte(planResultCall), []byte(answer)}
	p := planPartOf(t, CollectAllTurns(lines))
	if p.Plan != "# The plan\n- one" || p.Answer != "User has approved your plan." {
		t.Errorf("plan part = %+v", p)
	}
}

// toolUseResult belongs to the record. With two results in it, it cannot say whose plan it holds.
func TestPlanFromToolUseResultNeedsASingleResult(t *testing.T) {
	two := `{"type":"user","message":{"content":[` +
		`{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan."},` +
		`{"type":"tool_result","tool_use_id":"p2","content":"User has approved your plan."}]},` +
		`"toolUseResult":{"plan":"# Whose?"}}`
	calls := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{}},{"type":"tool_use","id":"p2","name":"ExitPlanMode","input":{}}]}}`
	lines := [][]byte{[]byte(calls), []byte(two)}
	for _, tn := range CollectTurns(lines, 0, len(lines)) {
		for _, p := range tn.Parts {
			if p.Kind == "plan" && p.Plan != "" {
				t.Errorf("a plan was given to %s from a record with two results: %+v", p.QID, p)
			}
		}
	}
}

func TestSettleBodilessPlans(t *testing.T) {
	const (
		prompt = `{"type":"user","message":{"content":"plan it"}}`
		next   = `{"type":"user","message":{"content":"never mind"}}`
	)
	keep := func(lines []string) [][]byte {
		var out [][]byte
		for _, l := range lines {
			out = append(out, []byte(l))
		}
		return out
	}
	settleAs := func(all []string, lo, hi int, alive bool) ([]transcript.Turn, int) {
		lines := keep(all)
		turns := CollectTurnsHiding(lines, lo, hi, nil)
		return SettleBodilessPlans(turns, lines, hi, alive, HookPlan{})
	}
	settle := func(all []string, lo, hi int) ([]transcript.Turn, int) {
		return settleAs(all, lo, hi, true)
	}
	partsOf := func(turns []transcript.Turn, kind string) (n int) {
		for _, tn := range turns {
			for _, p := range tn.Parts {
				if p.Kind == kind {
					n++
				}
			}
		}
		return n
	}

	t.Run("result outside the window", func(t *testing.T) {
		all := []string{prompt, planResultCall, planResultAnswer}
		turns, hold := settle(all, 1, 2)
		p := planPartOf(t, turns)
		if p.Plan != "# The plan\n- one" || !strings.HasPrefix(p.Answer, "User has approved") || hold != -1 {
			t.Errorf("part = %+v, hold = %d", p, hold)
		}
	})
	t.Run("open call is withheld and held", func(t *testing.T) {
		all := []string{prompt, planResultCall}
		turns, hold := settle(all, 0, 2)
		if partsOf(turns, "plan")+partsOf(turns, "tool") != 0 || hold != 1 {
			t.Errorf("turns = %+v, hold = %d, want nothing of the call and the cursor held at 1", turns, hold)
		}
	})
	t.Run("a stopped session shows the tool line and holds nothing", func(t *testing.T) {
		turns, hold := settleAs([]string{prompt, planResultCall}, 0, 2, false)
		if partsOf(turns, "plan") != 0 || partsOf(turns, "tool") != 1 || hold != -1 {
			t.Errorf("turns = %+v, hold = %d", turns, hold)
		}
	})
	t.Run("a page short of the newest line shows the tool line", func(t *testing.T) {
		all := []string{prompt, planResultCall, `{"type":"assistant","message":{"content":[{"type":"text","text":"waiting"}]}}`}
		turns, hold := settle(all, 0, 2)
		if partsOf(turns, "plan") != 0 || partsOf(turns, "tool") != 1 || hold != -1 {
			t.Errorf("turns = %+v, hold = %d", turns, hold)
		}
	})
	t.Run("nothing after the held call is sent before it", func(t *testing.T) {
		later := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"ls"}}]}}`
		turns, hold := settle([]string{prompt, planResultCall, later}, 0, 3)
		if hold != 1 || len(turns) != 1 || turns[0].Role != "user" {
			t.Errorf("turns = %+v, hold = %d, want only the prompt and the cursor at 1", turns, hold)
		}
	})
	// Claude went back to its prompt with the dialog's result unwritten: nothing is waiting, so the
	// call is a tool line and what followed it is sent with it.
	for name, end := range map[string]string{
		"a final response": `{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`,
		"an API error":     `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"API Error: 529"}]}}`,
	} {
		t.Run("a turn ended after the call: "+name, func(t *testing.T) {
			turns, hold := settle([]string{prompt, planResultCall, end}, 0, 3)
			if partsOf(turns, "plan") != 0 || partsOf(turns, "tool") != 1 || hold != -1 || len(turns) != 3 {
				t.Errorf("turns = %+v, hold = %d", turns, hold)
			}
		})
	}
	t.Run("a subagent's final response does not end the call", func(t *testing.T) {
		side := `{"type":"assistant","isSidechain":true,"message":{"stop_reason":"end_turn","content":[{"type":"text","text":"sub done"}]}}`
		turns, hold := settle([]string{prompt, planResultCall, side}, 0, 3)
		if hold != 1 || partsOf(turns, "plan")+partsOf(turns, "tool") != 0 {
			t.Errorf("turns = %+v, hold = %d, want the call held", turns, hold)
		}
	})
	t.Run("closed without a result is a tool line", func(t *testing.T) {
		turns, hold := settle([]string{prompt, planResultCall, next}, 0, 3)
		if partsOf(turns, "plan") != 0 || partsOf(turns, "tool") != 1 || hold != -1 {
			t.Errorf("turns = %+v, hold = %d", turns, hold)
		}
	})
	t.Run("a verdict without a plan keeps the card", func(t *testing.T) {
		rejected := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected."}]},"toolUseResult":"Error: rejected"}`
		turns, hold := settle([]string{prompt, planResultCall, rejected}, 0, 3)
		p := planPartOf(t, turns)
		if p.Plan != "" || p.Answer == "" || hold != -1 {
			t.Errorf("part = %+v, hold = %d", p, hold)
		}
	})
	// Where no result can be waited for, the hook's record stands in for the body the transcript
	// lacks, and the block keeps the id a later result is matched by.
	t.Run("the hook's text where the call cannot be held", func(t *testing.T) {
		hook := HookPlan{Call: "p1", Text: "# Hook"}
		lines := keep([]string{prompt, planResultCall})
		settleHook := func(canHold bool, h HookPlan) ([]transcript.Turn, int) {
			return SettleBodilessPlans(CollectTurnsHiding(lines, 0, 2, nil), lines, 2, canHold, h)
		}
		turns, hold := settleHook(false, hook)
		p := planPartOf(t, turns)
		if p.Plan != "# Hook" || p.QID != "p1" || p.Answer != "" || partsOf(turns, "tool") != 0 || hold != -1 {
			t.Errorf("turns = %+v, hold = %d, want an undecided block with the hook's text", turns, hold)
		}
		for name, h := range map[string]HookPlan{"another call": {Call: "p2", Text: "# Hook"}, "no text": {Call: "p1"}, "no record": {}} {
			turns, _ := settleHook(false, h)
			if partsOf(turns, "plan") != 0 || partsOf(turns, "tool") != 1 {
				t.Errorf("%s: turns = %+v, want the tool line", name, turns)
			}
		}
		// A page that can hold the cursor waits for the result instead: the pending card shows the text.
		turns, hold = settleHook(true, hook)
		if partsOf(turns, "plan")+partsOf(turns, "tool") != 0 || hold != 1 {
			t.Errorf("turns = %+v, hold = %d, want the call held", turns, hold)
		}
		// Nor does a record that outlived its dialog bring back a call the conversation went on past:
		// a block here would be taken for the pending one and stripped.
		// Held or not, and whether a later prompt or the turn's end closed it.
		apiError := `{"type":"assistant","isApiErrorMessage":true,"message":{"content":[{"type":"text","text":"API Error: 529"}]}}`
		for name, end := range map[string]string{"a later prompt": next, "an ended turn": apiError} {
			for _, canHold := range []bool{true, false} {
				closed := keep([]string{prompt, planResultCall, end})
				turns, hold := SettleBodilessPlans(CollectTurnsHiding(closed, 0, 3, nil), closed, 3, canHold, hook)
				if partsOf(turns, "plan") != 0 || partsOf(turns, "tool") != 1 || hold != -1 {
					t.Errorf("%s, canHold=%v: turns = %+v, hold = %d, want the tool line", name, canHold, turns, hold)
				}
			}
		}
	})
	t.Run("every open call is followed in the same read", func(t *testing.T) {
		calls := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{}}]}}`
		second := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p2","name":"ExitPlanMode","input":{}}]}}`
		turns, hold := settle([]string{prompt, calls, second}, 0, 3)
		// The second call closed the first: a tool line. The second is open and held.
		if hold != 2 || partsOf(turns, "tool") != 1 || partsOf(turns, "plan") != 0 {
			t.Errorf("turns = %+v, hold = %d", turns, hold)
		}
	})
	t.Run("nothing to settle reads nothing", func(t *testing.T) {
		withPlan := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p9","name":"ExitPlanMode","input":{"plan":"# Own"}}]}}`
		lines := keep([]string{prompt, withPlan})
		turns := CollectTurnsHiding(lines, 0, 2, nil)
		// Lines that are not even JSON would fail any read of them.
		got, hold := SettleBodilessPlans(turns, [][]byte{[]byte("not json")}, 2, true, HookPlan{})
		if hold != -1 || planPartOf(t, got).Plan != "# Own" {
			t.Errorf("got %+v, hold = %d", got, hold)
		}
	})
}

// A rejection's toolUseResult is not an object (here a string), and a call with no id cannot be
// matched to a result at all: neither may panic or invent a body.
func TestPlanResultWithoutPlanText(t *testing.T) {
	for name, result := range map[string]string{
		"string":      `"Error: rejected"`,
		"no plan":     `{"filePath":"/x.md"}`,
		"plan number": `{"plan":3}`,
		"null":        `null`,
	} {
		t.Run(name, func(t *testing.T) {
			rejected := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected."}]},"toolUseResult":` + result + `}`
			lines := [][]byte{[]byte(planResultCall), []byte(rejected)}
			p := planPartOf(t, CollectTurns(lines, 0, len(lines)))
			if p.Plan != "" || p.Answer == "" {
				t.Errorf("plan part = %+v, want an empty body and the verdict", p)
			}
		})
	}
	call := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"ExitPlanMode","input":{}}]}}`
	for _, tn := range CollectTurns([][]byte{[]byte(call)}, 0, 1) {
		for _, p := range tn.Parts {
			if p.Kind == "plan" {
				t.Errorf("a call without an id became a plan block: %+v", p)
			}
		}
	}
}

// The input's own plan wins over the result's, and a plan in the input needs no result.
func TestPlanInInputIsKept(t *testing.T) {
	call := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{"plan":"# From input"}}]}}`
	lines := [][]byte{[]byte(call), []byte(planResultAnswer)}
	if p := planPartOf(t, CollectTurns(lines, 0, len(lines))); p.Plan != "# From input" {
		t.Errorf("plan = %q", p.Plan)
	}
}

// The whole-file answer map is sent on every poll; the plan body stays out of it.
func TestInteractionAnswersCarryNoPlanBody(t *testing.T) {
	lines := [][]byte{[]byte(planResultCall), []byte(planResultAnswer)}
	b, err := json.Marshal(CollectInteractionAnswers(lines))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "User has approved your plan.") {
		t.Fatalf("answers lost the verdict: %s", b)
	}
	if strings.Contains(string(b), "The plan") {
		t.Errorf("answers carry the plan body: %s", b)
	}
}

// A structured plan of nothing but whitespace is no plan: the approval text's is the one to read.
func TestBlankStructuredPlanFallsBackToTheApprovalText(t *testing.T) {
	answer := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan.\n\n## Approved Plan:\n# The plan\n- one"}]},"toolUseResult":{"plan":" \n"}}`
	lines := [][]byte{[]byte(planResultCall), []byte(answer)}
	if p := planPartOf(t, CollectAllTurns(lines)); p.Plan != "# The plan\n- one" {
		t.Errorf("plan = %q", p.Plan)
	}
}

// A result with no id still is a result of the record: the structured plan is not for the other.
func TestPlanFromToolUseResultCountsResultsWithoutAnID(t *testing.T) {
	rec := `{"type":"user","message":{"content":[` +
		`{"type":"tool_result","content":"stray"},` +
		`{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan."}]},` +
		`"toolUseResult":{"plan":"# Whose?"}}`
	lines := [][]byte{[]byte(planResultCall), []byte(rec)}
	for _, tn := range CollectTurns(lines, 0, len(lines)) {
		for _, p := range tn.Parts {
			if p.Kind == "plan" && p.Plan != "" {
				t.Errorf("plan = %q from a record with two results", p.Plan)
			}
		}
	}
}

// A plan edited in the dialog travels with its verdict, but only for a call recorded without a
// plan: that card may hold the hook's unedited text, while a call with its own plan keeps it.
func TestInteractionAnswersCarryAnEditedPlanOfABodilessCall(t *testing.T) {
	edited := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan.\n\n## Approved Plan (edited by user):\n# Edited\n- two"}]}}`
	got := CollectInteractionAnswers([][]byte{[]byte(planResultCall), []byte(edited)})["p1"]
	if got.Text != "User has approved your plan." || got.EditedPlan != "# Edited\n- two" {
		t.Errorf("answer = %+v", got)
	}

	// The structured body wins over the header's copy, as it does for the block itself.
	structured := strings.TrimSuffix(edited, "}") + `,"toolUseResult":{"plan":"# Structured"}}`
	lines := [][]byte{[]byte(planResultCall), []byte(structured)}
	if got := CollectInteractionAnswers(lines)["p1"].EditedPlan; got != "# Structured" {
		t.Errorf("edited plan = %q", got)
	}
	if p := planPartOf(t, CollectAllTurns(lines)); p.Plan != "# Structured" {
		t.Errorf("block plan = %q", p.Plan)
	}

	withInput := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{"plan":"# From input"}}]}}`
	if got := CollectInteractionAnswers([][]byte{[]byte(withInput), []byte(edited)})["p1"].EditedPlan; got != "" {
		t.Errorf("a call with its own plan got %q", got)
	}
}

// A result with no text still closed the dialog: the call is listed, so its history card is not
// taken for the pending one.
func TestInteractionAnswersListAPlanResultWithoutText(t *testing.T) {
	noText := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":""}]},"toolUseResult":{"plan":"# Plan"}}`
	got, ok := CollectInteractionAnswers([][]byte{[]byte(planResultCall), []byte(noText)})["p1"]
	if !ok || got != (InteractionAnswer{}) {
		t.Errorf("answer = %+v, listed = %v", got, ok)
	}
}

// A refused call's result reads "already approved", so is_error has to reach the card on every
// route: the window's own turns, the whole-file answer map, and a body-less block settled late.
func TestErroredPlanResultIsMarked(t *testing.T) {
	const content = `"content":"You are not in plan mode. If your plan was already approved, continue with implementation."`
	refused := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","is_error":true,` + content + `}]}}`
	approved := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan."}]}}`
	withPlan := `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{"plan":"# P"}}]}}`
	for _, c := range []struct {
		name, result string
		errored      bool
	}{{"refused", refused, true}, {"approved", approved, false}} {
		t.Run(c.name, func(t *testing.T) {
			lines := [][]byte{[]byte(withPlan), []byte(c.result)}
			if p := planPartOf(t, CollectTurns(lines, 0, len(lines))); p.Errored != c.errored {
				t.Errorf("window: errored = %v", p.Errored)
			}
			if a := CollectInteractionAnswers(lines)["p1"]; a.Errored != c.errored {
				t.Errorf("answer map: errored = %v", a.Errored)
			}
			// The call's window ends before the result, so only the whole file can settle it.
			lines = [][]byte{[]byte(planResultCall), []byte(c.result)}
			turns, _ := SettleBodilessPlans(CollectTurnsHiding(lines, 0, 1, nil), lines, 1, true, HookPlan{})
			if p := planPartOf(t, turns); p.Errored != c.errored || p.Answer == "" {
				t.Errorf("settled: part = %+v", p)
			}
		})
	}
}
