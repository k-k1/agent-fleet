package sessionx

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

const (
	planNothingSent = "何も送信していません。計画はまだ承認待ちの可能性があります。Console で計画を確認してください"
	planChatSent    = "この計画への回答は、チャットからすでに送信されています。計画がまだ承認待ちのときは、Console のターミナルで回答してください"
)

var planSent = map[string]string{
	"approve": "✓ 承認を送信しました。計画がまだ承認待ちのときは、Console のターミナルで回答してください",
	"reject":  "✓ 却下を送信しました。計画がまだ承認待ちのときは、Console のターミナルで回答してください",
}

func livePlanDialog(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../agents/claude/testdata/planmenu/2_1_351_width80.txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// tmuxScreen is a fake tmux whose launched pane is %3 and whose active pane is %9. Each field is a
// shell command run for that call; the zero value of capture and panes answers normally.
type tmuxScreen struct {
	screen  string
	panes   string
	capture string
	send    string
}

// install puts the fake first on PATH and returns the send-keys calls so far.
func (f tmuxScreen) install(t *testing.T) (sent func() []string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "keys.log")
	launched := "%3 0 4242 0 claude; " + session.ExitRecorder("planner") + "\n%9 0 4300 0 bash\n"
	for name, body := range map[string]string{"screen": f.screen, "launched": launched} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	or := func(cmd, normal string) string {
		if cmd == "" {
			return normal
		}
		return cmd
	}
	script := `#!/bin/sh
cd ` + bin + `
case "$1" in
  has-session) exit 0 ;;
  list-panes) case "$*" in *pane_start_command*) ` + or(f.panes, "cat launched") + ` ;; *) printf '0 %%3\n1 %%9\n' ;; esac ;;
  capture-pane) ` + or(f.capture, `[ "$4" = %3 ] && cat screen`) + ` ;;
  send-keys) ` + or(f.send, `echo "$@" >> `+log) + ` ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return func() []string {
		b, _ := os.ReadFile(log)
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
}

// overwrittenPlan is a waiting plan whose state another hook has overwritten. It returns the prefix
// and the token of its button ids.
func overwrittenPlan(t *testing.T, state string) (sid, button, tok string) {
	t.Helper()
	m, sid := planFileEnv(t, "")
	tok = raisePlan(t, sid, "# Plan", "toolu_1")
	overwritePlanState(t, sid, state)
	return sid, "af|pl|%|" + m.Name + "|", tok
}

func overwritePlanState(t *testing.T, sid, state string) {
	t.Helper()
	hook := `,"notification_type":"permission_prompt","message":"plan"}`
	if state == "working" {
		hook = `,"tool_name":"Bash"}`
	}
	feedStatusHook(t, state, `{"session_id":"`+sid+`"`+hook)
}

func planButton(prefix, choice, tok string) string {
	return strings.Replace(prefix, "%", choice, 1) + tok
}

// With the dialog on screen a button types its one key into the launched pane, whichever pane is
// active. The result is unknown, so from then on the chat, the Console and the automatic review type
// no second key for that plan, while a stop and the next plan still go through.
func TestPlanButtonDecidesTheDialogOnScreen(t *testing.T) {
	for _, state := range []string{"permission", "working"} {
		for choice, key := range map[string]string{"approve": "Enter", "reject": "Escape"} {
			t.Run(state+" "+choice, func(t *testing.T) {
				sid, button, tok := overwrittenPlan(t, state)
				sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
				if out := clickPlan(t, planButton(button, choice, tok)); out != planSent[choice] {
					t.Fatalf("outcome %q", out)
				}
				if got := sent(); len(got) != 1 || got[0] != "send-keys -t %3 "+key {
					t.Fatalf("keys sent: %q", got)
				}
				if st, _ := status.Read(sid); st.State != state || status.PendingPlanID(sid) == "" {
					t.Fatalf("the click changed the session: state %q, plan %q", st.State, status.PendingPlanID(sid))
				}

				// The dialog is still on the fake screen: claude missed the key, or has not read it yet.
				for _, c := range []string{"approve", "reject"} {
					if out := clickPlan(t, planButton(button, c, tok)); out != planChatSent {
						t.Errorf("a second %s click: %q", c, out)
					}
					if code, body := postPlanRespond(t, "planner", `{"decision":"`+c+`"}`, nil); code != 409 || !strings.Contains(body, "no_plan") {
						t.Errorf("/plan-respond %s: %d %s", c, code, body)
					}
				}
				if err := rejectPlannerPlan("planner", planPresentation(sid), nil); err != errPlanGone {
					t.Errorf("the automatic review: %v", err)
				}
				for _, body := range []string{`{"keys":["Enter"]}`, `{"keys":["Down","Enter"]}`, `{"seq":[{"t":"1"}]}`, `{"seq":[{"k":"Enter"}]}`} {
					if rec := postInput(t, "planner", body); rec.Code != 409 || !strings.Contains(rec.Body.String(), "plan_key_sent") {
						t.Errorf("Console input %s: %d %s", body, rec.Code, rec.Body)
					}
				}
				if got := sent(); len(got) != 1 {
					t.Fatalf("a second key was typed: %q", got)
				}
				if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 2 {
					t.Errorf("a stop was refused: %d %s, keys %q", rec.Code, rec.Body, sent())
				}

				next := raisePlan(t, sid, "# Plan", "toolu_2")
				overwritePlanState(t, sid, state)
				if out := clickPlan(t, planButton(button, "approve", next)); out != planSent["approve"] || len(sent()) != 3 {
					t.Errorf("the next plan's button: %q, keys %q", out, sent())
				}
			})
		}
	}
}

// Whatever the click cannot read as the dialog of this session gets no key, and leaves the plan to
// the Console.
func TestPlanButtonWithoutTheDialogOnScreen(t *testing.T) {
	dialog := livePlanDialog(t)
	for name, f := range map[string]tmuxScreen{
		"closed":                {screen: dialog + "\n────────\n❯ \n────────\n  ⏸ plan mode on (shift+tab to cycle)\n"},
		"blank":                 {screen: ""},
		"capture fails":         {screen: dialog, capture: "exit 1"},
		"launched pane unknown": {screen: dialog, panes: "printf '%%9 0 4300 0 bash\n'"},
		"copy mode":             {screen: dialog, panes: "sed 's/^%3 0/%3 1/' launched"},
	} {
		for _, choice := range []string{"approve", "reject"} {
			t.Run(name+" "+choice, func(t *testing.T) {
				_, button, tok := overwrittenPlan(t, "permission")
				sent := f.install(t)
				if out := clickPlan(t, planButton(button, choice, tok)); out != planNothingSent || len(sent()) != 0 {
					t.Fatalf("%q, keys %q", out, sent())
				}
				if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 1 {
					t.Fatalf("the Console could not answer: %d %s", rec.Code, rec.Body)
				}
			})
		}
	}
}

// With the cursor on a row that does not approve, Enter is no approval. A rejection does not depend
// on the row.
func TestPlanButtonWithTheCursorOnAnotherRow(t *testing.T) {
	_, button, tok := overwrittenPlan(t, "permission")
	moved := strings.Replace(strings.Replace(livePlanDialog(t), "❯ 1.", "  1.", 1), "  3. Tell", "❯ 3. Tell", 1)
	sent := tmuxScreen{screen: moved}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); !strings.Contains(out, "承認以外の選択肢") || len(sent()) != 0 {
		t.Fatalf("approve: %q, keys %q", out, sent())
	}
	if out := clickPlan(t, planButton(button, "reject", tok)); out != planSent["reject"] || len(sent()) != 1 {
		t.Fatalf("reject: %q, keys %q", out, sent())
	}
}

// After any key from the Console claude may not have read it yet, so the chat types nothing on top.
// The Console itself may try again, as before.
func TestPlanButtonAfterAConsoleKey(t *testing.T) {
	for name, press := range map[string]func(t *testing.T) int{
		"approve": func(t *testing.T) int { return postInput(t, "planner", `{"keys":["Enter"]}`).Code },
		"move":    func(t *testing.T) int { return postInput(t, "planner", `{"keys":["Down"]}`).Code },
		"text":    func(t *testing.T) int { return postInput(t, "planner", `{"seq":[{"t":"1"}]}`).Code },
		"stop":    func(t *testing.T) int { return postTurn(t, "planner", `{"op":"interrupt"}`).Code },
	} {
		t.Run(name, func(t *testing.T) {
			_, button, tok := overwrittenPlan(t, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			if code := press(t); code != 200 || len(sent()) != 1 {
				t.Fatalf("the Console's key: %d, %q", code, sent())
			}
			if out := clickPlan(t, planButton(button, "reject", tok)); out != planNothingSent || len(sent()) != 1 {
				t.Fatalf("%q, keys %q", out, sent())
			}
			if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 2 {
				t.Fatalf("the Console could not try again: %d %s", rec.Code, rec.Body)
			}
		})
	}
}

// A key tmux refused never went out, and the plan stays open to everyone. One whose tmux call hung
// may have gone out, and counts as sent.
func TestPlanButtonWhenTheKeyFails(t *testing.T) {
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	planKeyTimeout = time.Second

	_, button, tok := overwrittenPlan(t, "permission")
	tmuxScreen{screen: livePlanDialog(t), send: "exit 1"}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planNothingSent {
		t.Fatalf("refused key: %q", out)
	}
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] || len(sent()) != 1 {
		t.Fatalf("after a refused key: %q, keys %q", out, sent())
	}

	_, button, tok = overwrittenPlan(t, "permission")
	tmuxScreen{screen: livePlanDialog(t), send: "exec sleep 20"}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); !strings.Contains(out, "確認できませんでした") {
		t.Fatalf("hung key: %q", out)
	}
	sent = tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 409 || len(sent()) != 0 {
		t.Fatalf("the Console typed over a key that may have gone out: %d, %q", rec.Code, sent())
	}
}

// All the tmux calls of a click share one deadline, because it holds the session's plan lock.
func TestPlanButtonSharesOneDeadline(t *testing.T) {
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	planKeyTimeout = time.Second
	for name, f := range map[string]tmuxScreen{
		"the pane lookup": {panes: "exec sleep 20"},
		"the capture":     {capture: "exec sleep 20"},
		"each a little":   {screen: livePlanDialog(t), panes: "sleep 0.6; cat launched", capture: "sleep 0.6; cat screen"},
	} {
		_, button, tok := overwrittenPlan(t, "permission")
		sent := f.install(t)
		start := time.Now()
		out := clickPlan(t, planButton(button, "approve", tok))
		// The kill grace of a tmux client (2 s) comes on top of the deadline.
		if took := time.Since(start); took > 8*time.Second || out != planNothingSent || len(sent()) != 0 {
			t.Errorf("%s hangs: %q after %v, keys %q", name, out, took, sent())
		}
	}
}

// Of a chat click and a Console key at the same moment exactly one goes out.
func TestPlanKeyClaimsExclude(t *testing.T) {
	_, sid := planFileEnv(t, "# Plan")
	status.Persist(sid, "permission")
	id := status.PendingPlanID(sid)
	for i := 0; i < 200; i++ {
		planKeysMu.Lock()
		delete(planKeys, "planner")
		planKeysMu.Unlock()
		var wg sync.WaitGroup
		var chat, console bool
		wg.Add(2)
		go func() { defer wg.Done(); chat, _ = claimChatPlanKey("planner", id) }()
		go func() { defer wg.Done(); console = noteConsolePlanKey("planner") }()
		wg.Wait()
		if chat == console {
			t.Fatalf("round %d: chat %v, console %v, want exactly one", i, chat, console)
		}
	}
}

// A plan left over from a rejection in the terminal is not what the Console's keys go to once the
// session is idle or asks a question, so they neither count against it nor are refused for it.
func TestConsoleKeysPastALeftoverPlan(t *testing.T) {
	sid, button, tok := overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "reject", tok)); out != planSent["reject"] {
		t.Fatalf("outcome %q", out)
	}
	status.Persist(sid, "idle")
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 2 {
		t.Fatalf("%d %s, keys %q", rec.Code, rec.Body, sent())
	}
}
