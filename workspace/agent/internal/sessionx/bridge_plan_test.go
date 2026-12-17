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

// After a Reject the state stays "plan" until something retires it. The same click delivered again must
// not type a second Escape, which would act on the composer.
func TestPlanRejectClickedTwiceWithoutADialogOnScreen(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys := fakeTmuxLogging(t)
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	for i := 0; i < 2; i++ {
		clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok)
		if keys() != 1 {
			t.Fatalf("click %d: %d keys sent, want 1", i+1, keys())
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

// Each button types its one key into the waiting dialog, also after the dialog's own permission
// prompt or a background subagent's tool overwrote the state. Only an approval marks the session
// working: after a rejection it is back at the composer. A repeated click types nothing more.
func TestPlanButtonKeys(t *testing.T) {
	overwrite := map[string]string{
		"plan":       "",
		"permission": `"notification_type":"permission_prompt","message":"plan"`,
		"working":    `"tool_name":"Bash"`,
	}
	screen := readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	for choice, key := range map[string]string{"approve": "Enter", "reject": "Escape"} {
		for state, hook := range overwrite {
			t.Run(choice+" "+state, func(t *testing.T) {
				m, sid := planFileEnv(t, "")
				sent := fakeTmuxKeyLog(t, screen)
				tok := raisePlan(t, sid, "# Plan", "toolu_1")
				if hook != "" {
					feedStatusHook(t, state, `{"session_id":"`+sid+`",`+hook+`}`)
				}
				if st, _ := status.Read(sid); st.State != state {
					t.Fatalf("state %q, want %q", st.State, state)
				}
				if out := clickPlan(t, "af|pl|"+choice+"|"+m.Name+"|"+tok); out != decisionFeedback(choice, false) {
					t.Fatalf("outcome %q", out)
				}
				if got := sent(); len(got) != 1 || !strings.HasSuffix(got[0], " "+key) {
					t.Fatalf("keys sent: %q, want one %s", got, key)
				}
				want := state
				if choice == "approve" {
					want = "working"
				}
				if st, _ := status.Read(sid); st.State != want {
					t.Errorf("state after the click %q, want %q", st.State, want)
				}
				for _, again := range []string{"approve", "reject"} {
					if out := clickPlan(t, "af|pl|"+again+"|"+m.Name+"|"+tok); out != "この確認はもう完了しています" || len(sent()) != 1 {
						t.Errorf("second click %s: %q, keys %q", again, out, sent())
					}
				}
			})
		}
	}
}

// A plan rejected in the terminal stays pending while the turn goes on. Its old buttons type
// nothing into the running turn or into another tool's permission prompt, and change nothing.
func TestPlanButtonWhenItsDialogIsNotOnScreen(t *testing.T) {
	const gone = "計画の承認画面を確認できなかったため、何も送信していません。Console で計画を確認してください"
	working := `"tool_name":"Bash"`
	permission := `"notification_type":"permission_prompt","message":"Claude needs your permission to use Bash"`
	for name, c := range map[string]struct{ state, hook, screen string }{
		"running turn":       {"working", working, readTestFile(t, "../tmuxx/testdata/footers/busy_tokens_early.txt")},
		"other permission":   {"permission", permission, readTestFile(t, "../agents/claude/testdata/permmenu/bash_four_options.txt")},
		"unreadable screen":  {"permission", permission, ""},
		"back at the prompt": {"permission", permission, readTestFile(t, "../tmuxx/testdata/footers/idle_plan_mode.txt")},
	} {
		for _, choice := range []string{"approve", "reject"} {
			t.Run(name+" "+choice, func(t *testing.T) {
				m, sid := planFileEnv(t, "")
				sent := fakeTmuxKeyLog(t, c.screen)
				tok := raisePlan(t, sid, "# Plan", "toolu_1")
				feedStatusHook(t, c.state, `{"session_id":"`+sid+`",`+c.hook+`}`)
				id := status.PendingPlanID(sid)
				if out := clickPlan(t, "af|pl|"+choice+"|"+m.Name+"|"+tok); out != gone || len(sent()) != 0 {
					t.Errorf("%q, keys %q", out, sent())
				}
				if st, _ := status.Read(sid); st.State != c.state || status.PendingPlanID(sid) != id {
					t.Errorf("the refused click changed the session: state %q, plan %q", st.State, status.PendingPlanID(sid))
				}
			})
		}
	}
}

// Once the cursor was moved off the approving rows, Enter would not approve: Approve types nothing.
// Reject does not depend on the row.
func TestPlanButtonWithAnotherRowSelected(t *testing.T) {
	screen := readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	screen = strings.Replace(strings.Replace(screen, "❯ 1.", "  1.", 1), "  3. Tell", "❯ 3. Tell", 1)
	for _, prompt := range []bool{false, true} {
		m, sid := planFileEnv(t, "")
		sent := fakeTmuxKeyLog(t, screen)
		tok := raisePlan(t, sid, "# Plan", "toolu_1")
		if prompt {
			feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
		}
		if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out == decisionFeedback("approve", false) || len(sent()) != 0 {
			t.Errorf("approve: %q, keys %q", out, sent())
		}
		if out := clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok); out != decisionFeedback("reject", false) || len(sent()) != 1 {
			t.Errorf("reject: %q, keys %q", out, sent())
		}
	}
}

// A chat decision typed into the dialog on screen is the plan's one decision: the Console's next one
// would reach the turn the approval started, or the composer.
func TestPlanButtonDecidesForTheConsoleToo(t *testing.T) {
	screen := readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	for _, prompt := range []bool{false, true} {
		for _, choice := range []string{"approve", "reject"} {
			m, sid := planFileEnv(t, "")
			sent := fakeTmuxKeyLog(t, screen)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			if prompt {
				feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
			}
			clickPlan(t, "af|pl|"+choice+"|"+m.Name+"|"+tok)
			if code, body := postPlanRespond(t, m.Name, `{"decision":"reject"}`, nil); code != 409 || len(sent()) != 1 {
				t.Errorf("prompt=%v, %s: the Console decided again: %d %s, keys %q", prompt, choice, code, body, sent())
			}
		}
	}
}

// claude can miss a key. While the dialog stays open the click has decided nothing: the message does
// not claim it, and the Console can still answer.
func TestPlanButtonWhenTheKeyIsMissed(t *testing.T) {
	screen := readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	for _, state := range []string{"plan", "permission"} {
		m, sid := planFileEnv(t, "")
		sent := fakeTmuxPane(t, "4242", screen, screen)
		tok := raisePlan(t, sid, "# Plan", "toolu_1")
		if state == "permission" {
			feedStatusHook(t, state, `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
		}
		if out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok); out == decisionFeedback("approve", false) || len(sent()) != 1 {
			t.Errorf("%s: %q, keys %q", state, out, sent())
		}
		if st, _ := status.Read(sid); st.State != state {
			t.Errorf("state %q after a missed key, want %q", st.State, state)
		}
		decision := `{"decision":"approve"}`
		if state == "permission" { // the automatic review's decision needs the dialog's own state
			decision = `{"decision":"reject","expect_plan":"` + planPresentation(sid) + `"}`
		}
		if code, body := postPlanRespond(t, m.Name, decision, nil); code != 200 || len(sent()) != 2 {
			t.Errorf("%s: the open dialog could not be answered: %d %s, keys %q", state, code, body, sent())
		}
	}
}

// A pane that cannot be read after the key, or a tmux that hangs, says nothing about the dialog. The
// key most likely closed it, so nothing else may type one, and the lock comes back in time.
func TestPlanButtonWhenTheResultCannotBeRead(t *testing.T) {
	screen := readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	open := filepath.Join(t.TempDir(), "open")
	if err := os.WriteFile(open, []byte(screen), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, capture := range map[string]string{
		"fails":                "!exit 1",
		"hangs":                "!exec sleep 20",
		"fails after one look": "!if [ -e seen ]; then exit 1; fi; touch seen; cat " + open + "; exit",
	} {
		for _, choice := range []string{"approve", "reject"} {
			m, sid := planFileEnv(t, "")
			sent := fakeTmuxPane(t, "4242", screen, capture)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
			start := time.Now()
			out := clickPlan(t, "af|pl|"+choice+"|"+m.Name+"|"+tok)
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("%s: the click held the lock for %v", name, took)
			}
			if out == decisionFeedback(choice, false) || len(sent()) != 1 {
				t.Errorf("%s %s: %q, keys %q", name, choice, out, sent())
			}
			if code, body := postPlanRespond(t, m.Name, `{"decision":"reject"}`, nil); code != 409 || len(sent()) != 1 {
				t.Errorf("%s %s: the Console typed again: %d %s, keys %q", name, choice, code, body, sent())
			}
		}
	}
}

// A hook that reports while the click waits for the dialog to close is not overwritten.
func TestPlanApproveKeepsAStateReportedMeanwhile(t *testing.T) {
	screen := readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	m, sid := planFileEnv(t, "")
	gate := filepath.Join(t.TempDir(), "gate")
	sent := fakeTmuxPane(t, "4242", screen, "!while [ ! -e "+gate+" ]; do sleep 0.01; done; echo '❯ '; exit")
	tok := raisePlan(t, sid, "# Plan", "toolu_1")
	feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
	out := make(chan string, 1)
	go func() {
		pi, _ := bridge.ParseCustomID("af|pl|approve|" + m.Name + "|" + tok)
		s, _ := answerInteraction(pi)
		out <- s
	}()
	for i := 0; len(sent()) == 0; i++ {
		if i > 500 {
			t.Fatal("the click never typed its key")
		}
		time.Sleep(10 * time.Millisecond)
	}
	feedStatusHook(t, "idle", `{"session_id":"`+sid+`"}`)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := <-out; s != decisionFeedback("approve", false) {
		t.Errorf("outcome %q", s)
	}
	if st, _ := status.Read(sid); st.State != "idle" {
		t.Errorf("state %q, want the hook's idle", st.State)
	}
}

// The active pane shows the plan of another claude, one the member started in a split.
func TestPlanButtonWhenAnotherPaneIsActive(t *testing.T) {
	screen := readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	for _, choice := range []string{"approve", "reject"} {
		m, sid := planFileEnv(t, "")
		sent := fakeTmuxPane(t, "777", screen, "❯ \n")
		tok := raisePlan(t, sid, "# Plan", "toolu_1")
		feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
		out := clickPlan(t, "af|pl|"+choice+"|"+m.Name+"|"+tok)
		if _, decided := planDecided.Load(m.Name); decided || out == decisionFeedback(choice, false) || len(sent()) != 0 {
			t.Errorf("%s: %q, keys %q, decided %v", choice, out, sent(), decided)
		}
	}
}

// The next plan is on screen, but its record could be neither stored nor the old one removed: the
// old plan's button must not decide it.
func TestPlanButtonWhenTheOldPlanCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the directory mode")
	}
	m, sid := planFileEnv(t, "")
	sent := fakeTmuxKeyLog(t, readTestFile(t, "../agents/claude/testdata/planmenu/2_1_351_width80.txt"))
	tok := raisePlan(t, sid, "# Plan A", "toolu_1")
	feedStatusHook(t, "working", `{"session_id":"`+sid+`","tool_name":"Bash"}`)
	dir := filepath.Join(paths.AgentStateDir(), "pending-plan")
	for _, d := range []string{filepath.Join(dir, fstore.StagingSubdir), dir} {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
	}
	feedStatusHook(t, "plan", `{"session_id":"`+sid+`","tool_name":"ExitPlanMode","tool_use_id":"toolu_2","tool_input":{"plan":"# Plan B"}}`)
	if next := queuedPlan(t); next.PlanToken != "" {
		t.Errorf("the notification carries token %q for a plan that was not stored", next.PlanToken)
	}
	for _, prompt := range []bool{false, true} {
		if prompt {
			feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
		}
		for _, choice := range []string{"approve", "reject"} {
			if out := clickPlan(t, "af|pl|"+choice+"|"+m.Name+"|"+tok); out != "この確認はもう完了しています" || len(sent()) != 0 {
				t.Errorf("prompt=%v, %s: %q, keys %q", prompt, choice, out, sent())
			}
		}
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
