package sessionx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// raisePlan runs the ExitPlanMode hook and returns the token the queued chat notification gave
// its buttons. call is the tool_use id, "" for a hook that carries none.
func raisePlan(t *testing.T, sid, plan, call string) string {
	t.Helper()
	feedStatusHook(t, "plan", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode","tool_use_id":"`+call+`","tool_input":{"plan":"`+plan+`"}}`)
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
			for _, calls := range [][2]string{{"toolu_1", "toolu_2"}, {"", ""}} {
				t.Run(choice+" "+next+" "+calls[0], func(t *testing.T) {
					m, sid := planFileEnv(t, "")
					keys := fakeTmuxLogging(t)
					id := "af|pl|" + choice + "|" + m.Name

					old := raisePlan(t, sid, "# Plan A", calls[0])
					capturedAt, _ := status.PendingPlanAt(sid)
					// Handled in the Console, then the turn went on.
					feedStatusHook(t, "working", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode"}`)
					if calls[0] == "" {
						time.Sleep(20 * time.Millisecond) // only the capture time tells them apart
					}
					current := raisePlan(t, sid, next, calls[1])
					if calls[1] != "" { // the call id alone tells them apart
						if err := os.Chtimes(filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md"), capturedAt, capturedAt); err != nil {
							t.Fatal(err)
						}
					}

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
}

// Neither button does anything once the pending plan is gone while the state still reads plan (a
// closing hook caught between its two writes). An id without a token must not match "none pending".
func TestPlanButtonWithNoPendingPlan(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys := fakeTmuxLogging(t)
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	status.RemovePendingPlan(sid)
	for _, id := range []string{"af|pl|approve|" + m.Name, "af|pl|approve|" + m.Name + "|" + tok} {
		if out := clickPlan(t, id); out != "この確認はもう完了しています" || keys() != 0 {
			t.Errorf("%s: %q, %d keys sent", id, out, keys())
		}
	}
}

// What may change under a waiting plan leaves its button valid, and leaves it answered once
// answered: the plan file path (a background subagent writing its own plan file) and a second run
// of the same hook call.
func TestPlanButtonSurvivesChangesUnderAWaitingPlan(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys := fakeTmuxLogging(t)
	status.WritePlanFile(sid, "/p/plan.md")
	disturb := func(path string) {
		time.Sleep(20 * time.Millisecond) // the second run moves the capture time
		feedStatusHook(t, "plan", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode","tool_use_id":"toolu_1","tool_input":{"plan":"# Plan"}}`)
		status.WritePlanFile(sid, path)
	}
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	disturb("/p/plan-agent.md")
	if code, body := postPlanRespond(t, m.Name, `{"decision":"reject"}`, nil); code != 200 {
		t.Fatalf("console decision: %d %s", code, body)
	}
	first := keys()
	disturb("/p/plan-agent2.md")
	if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out != "この確認はもう完了しています" || keys() != first {
		t.Fatalf("the answered plan took a second decision: %q, keys %d -> %d", out, first, keys())
	}

	m, sid = planFileEnv(t, "")
	tok = raisePlan(t, sid, "# Plan", "toolu_1")
	disturb("/p/plan-agent.md")
	if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out != decisionFeedback("approve", false) || keys() == first {
		t.Fatalf("the waiting plan's button: %q, %d keys sent", out, keys())
	}
}

// A click typed before claude drew the dialog went into nothing. When the dialog's own permission
// prompt arrives after it, the Console can still answer the plan.
func TestPlanClickBeforeTheDialogLeavesTheConsoleAble(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys := fakeTmuxLogging(t)
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok)
	first := keys()
	if code, _ := postPlanRespond(t, m.Name, `{"decision":"approve"}`, nil); code != 409 || keys() != first {
		t.Fatalf("a second decision with no sign of the dialog: %d, keys %d -> %d", code, first, keys())
	}
	feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
	if code, body := postPlanRespond(t, m.Name, `{"decision":"approve"}`, nil); code != 200 || keys() == first {
		t.Fatalf("the Console could not answer the open dialog: %d %s", code, body)
	}
}

// The Console and the chat share one decision per presentation, also when the second one arrives
// while the first is still typing its key.
func TestPlanButtonAndConsoleDecideOnce(t *testing.T) {
	const closed = "この確認はもう完了しています"
	for _, first := range []string{"console", "chat"} {
		t.Run(first+" first", func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			dir := t.TempDir()
			log, gate := filepath.Join(dir, "keys.log"), filepath.Join(dir, "gate")
			// send-keys logs its key, then blocks until the gate file exists.
			script := "#!/bin/sh\ncase \"$1\" in\n  has-session) exit 0 ;;\n  list-panes) printf '1 %%3\\n' ;;\n" +
				"  send-keys) echo \"$@\" >> " + log + "; while [ ! -e " + gate + " ]; do sleep 0.01; done ;;\nesac\n"
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			keys := func() int { b, _ := os.ReadFile(log); return strings.Count(string(b), "\n") }
			tok := raisePlan(t, sid, "# Plan", "toolu_1")

			answers := map[string]func() bool{ // true = the decision was taken
				"console": func() bool {
					code, _ := postPlanRespond(t, m.Name, `{"decision":"approve"}`, nil)
					return code == 200
				},
				"chat": func() bool {
					pi, _ := bridge.ParseCustomID("af|pl|approve|" + m.Name + "|" + tok)
					out, err := answerInteraction(pi)
					return err == nil && out != closed
				},
			}
			second := map[string]string{"console": "chat", "chat": "console"}[first]
			one, two := make(chan bool, 1), make(chan bool, 1)
			go func() { one <- answers[first]() }()
			for i := 0; keys() == 0; i++ {
				if i > 500 {
					t.Fatal("the first decision never typed its key")
				}
				time.Sleep(10 * time.Millisecond)
			}
			go func() { two <- answers[second]() }()
			time.Sleep(200 * time.Millisecond) // long enough for an unserialised second key
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if a, b := <-one, <-two; !a || b || keys() != 1 {
				t.Fatalf("%s taken=%v, %s taken=%v, %d keys sent", first, a, second, b, keys())
			}
		})
	}
}
