package sessionx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// raisePlan runs the ExitPlanMode hook and returns the token the queued chat notification gave
// its buttons. call is the tool_use id, "" for a hook that carries none.
func raisePlan(t *testing.T, sid, plan, call string) string {
	t.Helper()
	feedStatusHook(t, "plan", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode","tool_use_id":"`+call+`","tool_input":{"plan":"`+plan+`"}}`)
	m := queuedPlan(t)
	if m.PlanToken == "" {
		t.Fatalf("the queued notification carries no plan token: %+v", m)
	}
	return m.PlanToken
}

// queuedPlan takes the one plan notification off the chat bridge's queue.
func queuedPlan(t *testing.T) bridge.Message {
	t.Helper()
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
	if err := json.Unmarshal(b, &m); err != nil || m.Kind != "plan-approval" {
		t.Fatalf("queued notification: %s (%v)", b, err)
	}
	return m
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
					current := raisePlan(t, sid, next, calls[1])
					// The capture time must not be what tells the two apart.
					if err := os.Chtimes(filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md"), capturedAt, capturedAt); err != nil {
						t.Fatal(err)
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

// A plan rejected in the terminal can leave its payload behind (no hook retires it). When the next
// plan cannot be stored, the old button must not decide it.
func TestPlanButtonWhenTheNextPlanCannotBeStored(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys := fakeTmuxLogging(t)
	tok := raisePlan(t, sid, "# Plan A", "toolu_1")
	feedStatusHook(t, "working", `{"session_id":"`+sid+`","tool_name":"Write"}`)
	staging := filepath.Join(paths.AgentStateDir(), "pending-plan", fstore.StagingSubdir)
	if err := os.Remove(staging); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staging, nil, 0o600); err != nil { // fails every write, for root too
		t.Fatal(err)
	}
	feedStatusHook(t, "plan", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode","tool_use_id":"toolu_2","tool_input":{"plan":"# Plan B"}}`)
	if st, _ := status.Read(sid); st.State != "plan" {
		t.Fatalf("state %q, want plan", st.State)
	}
	if m := queuedPlan(t); m.PlanToken != "" {
		t.Errorf("the notification carries token %q for a plan that was not stored", m.PlanToken)
	}
	if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out != "この確認はもう完了しています" || keys() != 0 {
		t.Fatalf("%q, %d keys sent", out, keys())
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

// Once the dialog's own permission prompt, or a background subagent's tool, has overwritten the state
// "plan", a click sends nothing and says the plan may still wait. It leaves the state and the plan
// alone, and the Console can still answer. A plan the Console has answered reads as completed.
func TestPlanButtonAfterTheStateWasOverwritten(t *testing.T) {
	const (
		waiting = "何も送信していません。計画はまだ承認待ちの可能性があります。Console で計画を確認してください"
		other   = "このボタンは、いま承認待ちの計画のものではありません。Console で計画を確認してください"
		closed  = "この確認はもう完了しています"
	)
	for state, hook := range map[string]string{
		"permission": `,"notification_type":"permission_prompt","message":"plan"}`,
		"working":    `,"tool_name":"Bash"}`,
	} {
		for _, choice := range []string{"approve", "reject"} {
			t.Run(state+" "+choice, func(t *testing.T) {
				m, sid := planFileEnv(t, "")
				keys := fakeTmuxLogging(t)
				tok := raisePlan(t, sid, "# Plan", "toolu_1")
				feedStatusHook(t, state, `{"session_id":"`+sid+`"`+hook)
				id := "af|pl|" + choice + "|" + m.Name

				for _, c := range []struct{ id, want string }{{id + "|" + tok, waiting}, {id + "|" + tok, waiting}, {id + "|0123456789ab", other}} {
					if out := clickPlan(t, c.id); out != c.want || keys() != 0 {
						t.Fatalf("%s: %q, %d keys sent, want %q and none", c.id, out, keys(), c.want)
					}
				}
				if st, _ := status.Read(sid); st.State != state || status.PendingPlanID(sid) == "" {
					t.Fatalf("the click changed the session: state %q, plan %q", st.State, status.PendingPlanID(sid))
				}
				if code, body := postPlanRespond(t, m.Name, `{"decision":"reject"}`, nil); code != 200 || keys() == 0 {
					t.Fatalf("the Console could not answer the plan: %d %s", code, body)
				}
				sent := keys()
				if out := clickPlan(t, id+"|"+tok); out != closed || keys() != sent {
					t.Fatalf("after the Console's decision: %q, keys %d -> %d", out, sent, keys())
				}
			})
		}
	}
}

// The same answer when the session is not running: an error would leave the chat message unchanged.
func TestPlanButtonAfterTheStateWasOverwrittenInAStoppedSession(t *testing.T) {
	m, sid := planFileEnv(t, "")
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); !strings.Contains(out, "何も送信していません") {
		t.Fatalf("outcome %q", out)
	}
}

// A plan rejected in the terminal stays pending. Once the session is idle, or a question is what it
// waits for, a click must not claim that the plan may still wait.
func TestPlanButtonWithALeftoverPlan(t *testing.T) {
	for _, c := range []struct {
		state    string
		question bool
	}{{"idle", false}, {"permission", true}, {"working", true}} {
		t.Run(c.state, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			keys := fakeTmuxLogging(t)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			if c.question {
				status.WritePendingQuestion(sid, json.RawMessage(`[{"question":"Q?","options":[{"label":"A"}]}]`))
			}
			status.Persist(sid, c.state)
			if status.PendingPlanID(sid) == "" {
				t.Fatal("the plan is not pending")
			}
			if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out != "この確認はもう完了しています" || keys() != 0 {
				t.Fatalf("%q, %d keys sent", out, keys())
			}
		})
	}
}

// A click typed before claude drew the dialog went into nothing, and its buttons are gone from the
// chat. The Console can still answer the plan.
func TestPlanClickBeforeTheDialogLeavesTheConsoleAble(t *testing.T) {
	for _, prompt := range []bool{false, true} { // the dialog's own permission prompt recorded or not
		m, sid := planFileEnv(t, "")
		keys := fakeTmuxLogging(t)
		tok := raisePlan(t, sid, "# Plan", "toolu_1")
		clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok)
		first := keys()
		if prompt {
			feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
		}
		if code, body := postPlanRespond(t, m.Name, `{"decision":"approve"}`, nil); code != 200 || keys() == first {
			t.Errorf("prompt=%v: the Console could not answer the open dialog: %d %s", prompt, code, body)
		}
	}
}

// A chat click that arrives while the Console's decision is still typing its key waits for it and
// then sends nothing.
func TestPlanButtonWaitsForTheConsoleDecision(t *testing.T) {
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

	code := make(chan int, 1)
	go func() {
		c, _ := postPlanRespond(t, m.Name, `{"decision":"reject"}`, nil)
		code <- c
	}()
	for i := 0; keys() == 0; i++ {
		if i > 500 {
			t.Fatal("the Console's decision never typed its key")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// With the first key still blocked, a click that did not wait types a second one.
	out := make(chan string, 1)
	go func() {
		pi, _ := bridge.ParseCustomID("af|pl|approve|" + m.Name + "|" + tok)
		s, _ := answerInteraction(pi)
		out <- s
	}()
	for i := 0; i < 50 && keys() == 1; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c, s := <-code, <-out; c != 200 || s != "この確認はもう完了しています" || keys() != 1 {
		t.Fatalf("console %d, chat %q, %d keys sent", c, s, keys())
	}
}

// Each button types its one key. Only an approval marks the session working: after a rejection it
// is back at the composer, where no hook would clear the mark. A repeated click types nothing more.
func TestPlanButtonKeys(t *testing.T) {
	for _, c := range []struct{ choice, key, state string }{{"approve", "Enter", "working"}, {"reject", "Escape", "plan"}} {
		t.Run(c.choice, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			sent := fakeTmuxKeyLog(t)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			if out := clickPlan(t, "af|pl|"+c.choice+"|"+m.Name+"|"+tok); out != decisionFeedback(c.choice, false) {
				t.Fatalf("outcome %q", out)
			}
			if got := sent(); len(got) != 1 || !strings.HasSuffix(got[0], " "+c.key) {
				t.Fatalf("keys sent: %q, want one %s", got, c.key)
			}
			if st, _ := status.Read(sid); st.State != c.state {
				t.Errorf("state after the click %q, want %q", st.State, c.state)
			}
			for _, again := range []string{"approve", "reject"} {
				if out := clickPlan(t, "af|pl|"+again+"|"+m.Name+"|"+tok); out != "この確認はもう完了しています" || len(sent()) != 1 {
					t.Errorf("second click %s: %q, keys %q", again, out, sent())
				}
			}
		})
	}
}
