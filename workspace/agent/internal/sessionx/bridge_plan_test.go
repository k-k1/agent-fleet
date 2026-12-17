package sessionx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// raisePlan runs the ExitPlanMode hook and returns the token the queued chat notification gave
// its buttons.
func raisePlan(t *testing.T, sid, plan string) string {
	t.Helper()
	feedStatusHook(t, "plan", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode","tool_input":{"plan":"`+plan+`"}}`)
	files, _ := filepath.Glob(filepath.Join(paths.AgentStateDir(), "bridge-queue", "*.json"))
	if len(files) != 1 {
		t.Fatalf("%d queued notifications, want 1", len(files))
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(files[0])
	var m bridge.Message
	if err := json.Unmarshal(b, &m); err != nil || m.Kind != "plan-approval" || m.PlanToken == "" {
		t.Fatalf("queued notification carries no plan token: %s (%v)", b, err)
	}
	return m.PlanToken
}

func clickPlan(t *testing.T, id string) string {
	t.Helper()
	pi, ok := bridge.ParseCustomID(id)
	if !ok {
		t.Fatalf("button id %q did not parse", id)
	}
	out, err := answerInteraction(pi)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A button decides only the plan it was posted for: one left in the chat after its plan was
// handled elsewhere sends no key to the dialog of the next plan, the same text presented again
// included, and neither does an id posted before tokens existed.
func TestPlanButtonDecidesOnlyItsOwnPlan(t *testing.T) {
	const gone = "このボタンは、いま承認待ちの計画のものではありません。Console で計画を確認してください"
	for _, choice := range []string{"approve", "reject"} {
		for _, next := range []string{"# Plan B", "# Plan A"} {
			t.Run(choice+" "+next, func(t *testing.T) {
				m, sid := planFileEnv(t, "")
				keys := fakeTmuxLogging(t)
				id := "af|pl|" + choice + "|" + m.Name

				old := raisePlan(t, sid, "# Plan A")
				// Handled in the Console, then the turn went on.
				feedStatusHook(t, "working", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode"}`)
				current := raisePlan(t, sid, next)

				for _, stale := range []string{id + "|" + old, id} {
					if out := clickPlan(t, stale); out != gone || keys() != 0 {
						t.Fatalf("stale button %q: %q, %d keys sent", stale, out, keys())
					}
					if st, _ := status.Read(sid); st.State != "plan" {
						t.Fatalf("stale button %q moved the state to %q", stale, st.State)
					}
				}
				if out := clickPlan(t, id+"|"+current); out != decisionFeedback(choice, false) || keys() == 0 {
					t.Fatalf("the current plan's button: %q, %d keys sent", out, keys())
				}
			})
		}
	}
}

// The plan file path may change under a waiting plan (a background subagent writing its own plan
// file). The button posted for the plan still works.
func TestPlanButtonSurvivesAPlanFileChange(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys := fakeTmuxLogging(t)
	status.WritePlanFile(sid, "/p/plan.md")
	tok := raisePlan(t, sid, "# Plan")
	status.WritePlanFile(sid, "/p/plan-agent.md")
	if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out != decisionFeedback("approve", false) || keys() == 0 {
		t.Fatalf("%q, %d keys sent", out, keys())
	}
}

// The Console and the chat share one decision per presentation: the click that comes second,
// before the hook retired the card, sends nothing.
func TestPlanButtonAndConsoleDecideOnce(t *testing.T) {
	const closed = "この確認はもう完了しています"
	t.Run("console first", func(t *testing.T) {
		m, sid := planFileEnv(t, "")
		keys := fakeTmuxLogging(t)
		tok := raisePlan(t, sid, "# Plan")
		if code, body := postPlanRespond(t, m.Name, `{"decision":"reject"}`, nil); code != 200 {
			t.Fatalf("console decision: %d %s", code, body)
		}
		first := keys()
		if st, _ := status.Read(sid); st.State != "plan" {
			t.Fatalf("state %q: the case needs the card not retired yet", st.State)
		}
		if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out != closed || keys() != first {
			t.Fatalf("second decision: %q, keys %d -> %d", out, first, keys())
		}
	})
	t.Run("chat first", func(t *testing.T) {
		m, sid := planFileEnv(t, "")
		keys := fakeTmuxLogging(t)
		tok := raisePlan(t, sid, "# Plan")
		clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok)
		first := keys()
		if first == 0 {
			t.Fatal("the click sent no key")
		}
		if code, _ := postPlanRespond(t, m.Name, `{"decision":"reject"}`, nil); code != 409 || keys() != first {
			t.Fatalf("second decision: %d, keys %d -> %d", code, first, keys())
		}
	})
}
