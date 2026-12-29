package sessionx

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// planConsoleSent is the chat's answer when the Console or /plan-respond already typed a key.
const planConsoleSent = "この計画への回答は、Console からすでに送信されています。計画がまだ承認待ちのときは、Console のターミナルで回答してください"

// A deciding key from the Console's raw input or a stop may not have been read yet: /plan-respond
// (the plan card, the automatic review) types no second key on top of it.
func TestPlanRespondAfterAConsoleKey(t *testing.T) {
	for name, press := range map[string]func(t *testing.T) int{
		"approve": func(t *testing.T) int { return postInput(t, "planner", `{"keys":["Enter"]}`).Code },
		"escape":  func(t *testing.T) int { return postInput(t, "planner", `{"keys":["Escape"]}`).Code },
		"text":    func(t *testing.T) int { return postInput(t, "planner", `{"seq":[{"t":"1"}]}`).Code },
		"stop":    func(t *testing.T) int { return postTurn(t, "planner", `{"op":"interrupt"}`).Code },
	} {
		t.Run(name, func(t *testing.T) {
			sid, _, _ := overwrittenPlan(t, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			if code := press(t); code != 200 || len(sent()) != 1 {
				t.Fatalf("the Console's key: %d, %q", code, sent())
			}
			check := func(when string) {
				t.Helper()
				for _, decision := range []string{"approve", "reject"} {
					if code, body := postPlanRespond(t, "planner", `{"decision":"`+decision+`"}`, nil); code != 409 ||
						!strings.Contains(body, "plan_answered") || len(sent()) != 1 {
						t.Fatalf("%s: /plan-respond %s: %d %s, keys %q", when, decision, code, body, sent())
					}
				}
				if err := rejectPlannerPlan("planner", planPresentation(sid), nil); err != errPlanGone || len(sent()) != 1 {
					t.Fatalf("%s: the automatic review: %v, keys %q", when, err, sent())
				}
			}
			check("in memory")
			planKeysMu.Lock() // a restarted Agent has only the file
			clear(planKeys)
			planKeysMu.Unlock()
			check("after a restart")
		})
	}
}

// A Console key that closes no dialog (a cursor move, a mode toggle) leaves the card able to decide.
func TestPlanRespondAfterAKeyThatDecidesNothing(t *testing.T) {
	for _, key := range []string{"Down", "BTab"} {
		t.Run(key, func(t *testing.T) {
			overwrittenPlan(t, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			if rec := postInput(t, "planner", `{"keys":["`+key+`"]}`); rec.Code != 200 || len(sent()) != 1 {
				t.Fatalf("the Console's key: %d %s", rec.Code, rec.Body)
			}
			if code, body := postPlanRespond(t, "planner", `{"decision":"reject"}`, nil); code != 200 || len(sent()) != 2 {
				t.Fatalf("/plan-respond: %d %s, keys %q", code, body, sent())
			}
		})
	}
}

// While a send or a stop has the terminal, or a batch of Console keys is typing, /plan-respond waits a
// bounded time and then types nothing, and so does a chat click in the state "plan".
func TestPlanDecisionsWhileTheTerminalIsTaken(t *testing.T) {
	for name, take := range map[string]func() (release func()){
		"terminal": func() func() { unlock, _ := lockTerminal("planner", 0); return unlock },
		"keys":     func() func() { g := planKeyGate("planner"); g.RLock(); return g.RUnlock },
	} {
		t.Run(name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			// Both are global: released by the defer too, when clickPlan fails the test.
			release := sync.OnceFunc(take())
			defer release()
			code, body := postPlanRespond(t, m.Name, `{"decision":"approve"}`, nil)
			out := clickPlan(t, "af|pl|approve|"+m.Name+"|"+tok)
			release()
			if code != 409 || !strings.Contains(body, "plan_busy") || out != planNothingSent || len(sent()) != 0 {
				t.Fatalf("/plan-respond %d %s, chat %q, keys %q", code, body, out, sent())
			}
			if code, body := postPlanRespond(t, m.Name, `{"decision":"approve"}`, nil); code != 200 || len(sent()) != 1 {
				t.Fatalf("once it is free: %d %s, keys %q", code, body, sent())
			}
		})
	}
}

// After /plan-respond the Console's raw keys type no second decision for the same plan, while keys
// that decide nothing and a stop still go out.
func TestConsoleKeysAfterPlanRespond(t *testing.T) {
	overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if code, body := postPlanRespond(t, "planner", `{"decision":"approve"}`, nil); code != 200 || len(sent()) != 1 {
		t.Fatalf("/plan-respond: %d %s, keys %q", code, body, sent())
	}
	for _, body := range []string{`{"keys":["Enter"]}`, `{"seq":[{"t":"1"}]}`} {
		if rec := postInput(t, "planner", body); rec.Code != 409 || !strings.Contains(rec.Body.String(), "plan_answered") || len(sent()) != 1 {
			t.Fatalf("%s: %d %s, keys %q", body, rec.Code, rec.Body, sent())
		}
	}
	if rec := postInput(t, "planner", `{"keys":["Down"]}`); rec.Code != 200 || len(sent()) != 2 {
		t.Fatalf("a key that decides nothing: %d %s, keys %q", rec.Code, rec.Body, sent())
	}
	if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 3 {
		t.Fatalf("a stop: %d %s, keys %q", rec.Code, rec.Body, sent())
	}
}

// The plan card names the presentation it shows: a decision for one that was replaced meanwhile
// types nothing, and one for the plan that waits goes through.
func TestPlanRespondNamesThePresentation(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys := fakeTmuxLogging(t)
	old := raisePlan(t, sid, "# Plan A", "toolu_1")
	status.WritePendingPlanCall(sid, "# Plan B", "toolu_2") // revised before the card was answered
	tok := planButtonToken(status.PendingPlanID(sid))
	if tok == "" || old == tok {
		t.Fatalf("tokens %q and %q", old, tok)
	}
	if code, body := postPlanRespond(t, m.Name, `{"decision":"approve","plan_token":"`+old+`"}`, nil); code != 409 ||
		!strings.Contains(body, "plan_changed") || keys() != 0 {
		t.Fatalf("a decision for the replaced plan: %d %s, %d keys", code, body, keys())
	}
	if code, body := postPlanRespond(t, m.Name, `{"decision":"approve","plan_token":"`+tok+`"}`, nil); code != 200 || keys() != 1 {
		t.Fatalf("a decision for the plan that waits: %d %s, %d keys", code, body, keys())
	}
}

// A chat button in the state "plan" types no key on top of one the Console typed for that plan. (An
// Enter is left out: it marks the session working, and the click then takes the other path.)
func TestPlanButtonInThePlanStateAfterAConsoleKey(t *testing.T) {
	for name, press := range map[string]func(t *testing.T) int{
		"text": func(t *testing.T) int { return postInput(t, "planner", `{"seq":[{"t":"1"}]}`).Code },
		"stop": func(t *testing.T) int { return postTurn(t, "planner", `{"op":"interrupt"}`).Code },
	} {
		t.Run(name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			if code := press(t); code != 200 || len(sent()) != 1 {
				t.Fatalf("the Console's key: %d, %q", code, sent())
			}
			if st, _ := status.Read(sid); st.State != "plan" {
				t.Fatalf("state %q, want plan", st.State)
			}
			if out := clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok); out != planConsoleSent || len(sent()) != 1 {
				t.Fatalf("%q, keys %q", out, sent())
			}
		})
	}
}

// A batch of Console keys that arrives while /plan-respond is typing its key waits for it, and then
// types nothing: the decision is recorded before the gate is given back.
func TestConsoleKeysWaitForPlanRespond(t *testing.T) {
	overwrittenPlan(t, "permission")
	dir := t.TempDir()
	started, gate := filepath.Join(dir, "started"), filepath.Join(dir, "gate")
	sent := tmuxScreen{
		screen: livePlanDialog(t),
		send:   `touch ` + started + `; while [ ! -e ` + gate + ` ]; do sleep 0.01; done`,
	}.install(t)
	code := make(chan int, 1)
	go func() {
		c, _ := postPlanRespond(t, "planner", `{"decision":"approve"}`, nil)
		code <- c
	}()
	for i := 0; ; i++ {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if i > 500 {
			t.Fatal("/plan-respond never typed its key")
		}
		time.Sleep(10 * time.Millisecond)
	}
	input := make(chan int, 1)
	go func() { input <- postInput(t, "planner", `{"keys":["Enter"]}`).Code }()
	time.Sleep(200 * time.Millisecond) // a batch that did not wait would be blocked in its key now
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if c, in := <-code, <-input; c != 200 || in != 409 || len(sent()) != 1 {
		t.Fatalf("/plan-respond %d, Console keys %d, keys %q", c, in, sent())
	}
}

// The poll names the pending presentation with the token its card sends back.
func TestPendingPlanTokenOnThePoll(t *testing.T) {
	_, sid := planFileEnv(t, "")
	status.WritePendingPlanCall(sid, "# Plan", "toolu_1")
	resp := map[string]any{}
	surfacePendingPayloads(resp, sid, "plan", claude.Settled{})
	if resp["pendingPlan"] != "# Plan" || resp["pendingPlanToken"] != planButtonToken("call:toolu_1") {
		t.Fatalf("resp %v", resp)
	}
}
