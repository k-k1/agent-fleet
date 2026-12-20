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
	if v := PlanVerdict(p.Answer); v != PlanApproved {
		t.Errorf("verdict = %q, want approved", v)
	}
}

// Before the decision the call has no result: the block exists (so a pending card can be matched
// to it by id and the cursor held) and has no body yet.
func TestPlanWithoutInputOrResultIsAnEmptyBlock(t *testing.T) {
	lines := [][]byte{[]byte(planResultCall)}
	p := planPartOf(t, CollectTurns(lines, 0, len(lines)))
	if p.Plan != "" || p.Answer != "" || p.QID != "p1" {
		t.Errorf("plan part = %+v, want an open block with the call's id and no body", p)
	}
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
	if strings.Contains(string(b), "The plan") {
		t.Errorf("answers carry the plan body: %s", b)
	}
}
