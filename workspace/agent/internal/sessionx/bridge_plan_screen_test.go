package sessionx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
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

// tmuxScreen is a fake tmux. The session was launched in %3, which is active unless split is set, and
// then %9 is. Each other field is a shell command run in place of the normal answer.
type tmuxScreen struct {
	screen  string // what %3 shows
	split   bool
	panes   string // the lookup of the launched pane
	capture string
	check   string // the server's check of the pane before a chat key, "exit 1" for a pane that changed
	send    string // runs before a key is logged; $key is the key, $pane its pane
}

// install puts the fake first on PATH and returns the keys typed so far, as "pane key".
func (f tmuxScreen) install(t *testing.T) (sent func() []string) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "keys.log")
	launched := "%3 0 4242 0 claude; " + session.ExitRecorder("planner") + "\n%9 0 4300 0 bash\n"
	active := "1 %%3\\n0 %%9"
	if f.split {
		active = "0 %%3\\n1 %%9"
	}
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
key() { pane=$1; key=$2; ` + or(f.send, ":") + `; echo "$pane $key" >> keys.log; }
case "$1" in
  has-session) exit 0 ;;
  list-panes) case "$*" in *pane_start_command*) ` + or(f.panes, "cat launched") + ` ;; *) printf '` + active + `\n' ;; esac ;;
  capture-pane) ` + or(f.capture, `[ "$4" != %3 ] || cat screen`) + ` ;;
  send-keys) if [ "$4" = -l ]; then key "$3" "$6"; else key "$3" "$4"; fi ;;
  if-shell) if (case "$5" in *'#{pane_pid},4242'*'#{pane_in_mode},0'*) ;; *) exit 1 ;; esac; ` + or(f.check, ":") + `); then
      set -- $6; key "$3" "$4"; echo sent
    else echo refused; fi ;;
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

// writePlanTranscript writes a conversation that holds an answer to each of the given calls.
func writePlanTranscript(t *testing.T, sid string, answered ...string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","message":{"role":"user","content":"plan it"}}` + "\n"
	for _, id := range answered {
		body += `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"ExitPlanMode","input":{}}]}}` + "\n" +
			`{"type":"user","timestamp":"2026-12-18T00:00:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"rejected"}]}}` + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// overwrittenPlan is a waiting plan whose state another hook has overwritten. It returns the prefix
// and the token of its button ids.
func overwrittenPlan(t *testing.T, state string) (sid, button, tok string) {
	t.Helper()
	m, sid := planFileEnv(t, "")
	writePlanTranscript(t, sid)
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

// With the dialog on screen a button types its one key into it. The result is unknown, so from then
// on the chat, the Console and the automatic review type no second key for that plan, while a stop
// and the next plan still go through.
func TestPlanButtonDecidesTheDialogOnScreen(t *testing.T) {
	for _, state := range []string{"permission", "working"} {
		for choice, key := range map[string]string{"approve": "Enter", "reject": "Escape"} {
			t.Run(state+" "+choice, func(t *testing.T) {
				sid, button, tok := overwrittenPlan(t, state)
				sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
				if out := clickPlan(t, planButton(button, choice, tok)); out != planSent[choice] {
					t.Fatalf("outcome %q", out)
				}
				if got := sent(); len(got) != 1 || got[0] != "%3 "+key {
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
				if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 2 || sent()[1] != "%3 Escape" {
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
		"pane changed since":    {screen: dialog, check: "exit 1"},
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

// A tmux client that died or hung may have handed its key over, so it counts as sent: the server got
// the key in both cases here.
func TestPlanButtonWhenTheResultOfTheKeyIsLost(t *testing.T) {
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	planKeyTimeout = time.Second
	for name, end := range map[string]string{"killed": "kill -9 $$", "hung": "exec sleep 20"} {
		t.Run(name, func(t *testing.T) {
			_, button, tok := overwrittenPlan(t, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t), send: `echo "$pane $key" >> keys.log; ` + end}.install(t)
			if out := clickPlan(t, planButton(button, "approve", tok)); !strings.Contains(out, "確認できませんでした") || len(sent()) != 1 {
				t.Fatalf("outcome %q, keys %q", out, sent())
			}
			sent = tmuxScreen{screen: livePlanDialog(t)}.install(t)
			if out := clickPlan(t, planButton(button, "approve", tok)); out != planChatSent {
				t.Errorf("a second click: %q", out)
			}
			if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 409 || len(sent()) != 0 {
				t.Errorf("the Console typed over a key that may have gone out: %d, %q", rec.Code, sent())
			}
		})
	}
}

// A /plan-respond whose tmux call failed may have typed its key as well.
func TestPlanButtonAfterAFailedPlanRespond(t *testing.T) {
	_, button, tok := overwrittenPlan(t, "permission")
	tmuxScreen{screen: livePlanDialog(t), send: "kill -9 $$"}.install(t)
	if code, body := postPlanRespond(t, "planner", `{"decision":"approve"}`, nil); code != 500 {
		t.Fatalf("/plan-respond: %d %s", code, body)
	}
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "reject", tok)); out != planNothingSent || len(sent()) != 0 {
		t.Fatalf("%q, keys %q", out, sent())
	}
}

// A restarted Agent has only the files, and still types no second key.
func TestPlanKeysSurviveAnAgentRestart(t *testing.T) {
	restart := func() {
		planKeysMu.Lock()
		defer planKeysMu.Unlock()
		clear(planKeys)
	}
	_, button, tok := overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] {
		t.Fatalf("outcome %q", out)
	}
	restart()
	if out := clickPlan(t, planButton(button, "reject", tok)); out != planChatSent {
		t.Errorf("a second click: %q", out)
	}
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 409 {
		t.Errorf("the Console: %d %s", rec.Code, rec.Body)
	}
	if code, _ := postPlanRespond(t, "planner", `{"decision":"reject"}`, nil); code != 409 || len(sent()) != 1 {
		t.Errorf("/plan-respond: %d, keys %q", code, sent())
	}

	_, button, tok = overwrittenPlan(t, "permission")
	sent = tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 {
		t.Fatalf("the Console: %d %s", rec.Code, rec.Body)
	}
	restart()
	if out := clickPlan(t, planButton(button, "reject", tok)); out != planNothingSent || len(sent()) != 1 {
		t.Errorf("after a Console key: %q, keys %q", out, sent())
	}
}

// After a restart, a record that cannot be read may name a chat key: nothing but a stop is typed, and
// the stop does not write over the record. The next plan is free of it.
func TestPlanKeysUnreadable(t *testing.T) {
	restart := func() {
		planKeysMu.Lock()
		defer planKeysMu.Unlock()
		clear(planKeys)
	}
	sid, button, tok := overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] {
		t.Fatalf("outcome %q", out)
	}
	file := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".keys")
	good, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	bad := []byte("{")
	if err := os.WriteFile(file, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	refused := func(when string, keys int) {
		t.Helper()
		if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 409 {
			t.Errorf("%s, the Console: %d %s", when, rec.Code, rec.Body)
		}
		if code, _ := postPlanRespond(t, "planner", `{"decision":"reject"}`, nil); code != 409 {
			t.Errorf("%s, /plan-respond: %d", when, code)
		}
		if out := clickPlan(t, planButton(button, "reject", tok)); out == planSent["reject"] || len(sent()) != keys {
			t.Errorf("%s, the chat: %q, keys %q", when, out, sent())
		}
	}
	restart()
	refused("unreadable", 1)
	if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 2 {
		t.Fatalf("a stop: %d %s, keys %q", rec.Code, rec.Body, sent())
	}
	if b, _ := os.ReadFile(file); string(b) != string(bad) {
		t.Errorf("the stop wrote over the record: %q", b)
	}
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	refused("readable again", 2)

	if err := os.WriteFile(file, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	restart()
	next := raisePlan(t, sid, "# Plan", "toolu_2")
	overwritePlanState(t, sid, "permission")
	if out := clickPlan(t, planButton(button, "approve", next)); out != planSent["approve"] || len(sent()) != 3 {
		t.Errorf("the next plan: %q, keys %q", out, sent())
	}
}

// A key that cannot be recorded first is not typed.
func TestPlanButtonWhenTheKeyCannotBeRecorded(t *testing.T) {
	_, button, tok := overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	staging := filepath.Join(paths.AgentStateDir(), "pending-plan", fstore.StagingSubdir)
	if err := os.Remove(staging); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staging, nil, 0o600); err != nil { // fails every write, for root too
		t.Fatal(err)
	}
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planNothingSent || len(sent()) != 0 {
		t.Fatalf("%q, keys %q", out, sent())
	}
}

// When the hook of the next plan failed, the old plan is still the pending one, but the dialog on
// screen is not its own. Without a transcript that tells, nothing is typed either.
func TestPlanButtonOfAnAnsweredPlan(t *testing.T) {
	for name, transcript := range map[string]func(t *testing.T, sid string){
		"answered": func(t *testing.T, sid string) { writePlanTranscript(t, sid, "toolu_1") },
		"missing": func(t *testing.T, sid string) {
			if err := os.RemoveAll(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects")); err != nil {
				t.Fatal(err)
			}
		},
		"unfinished line": func(t *testing.T, sid string) {
			f, err := os.OpenFile(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", sid+".jsonl"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString(`{"type":"user","mess`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		for _, choice := range []string{"approve", "reject"} {
			t.Run(name+" "+choice, func(t *testing.T) {
				sid, button, tok := overwrittenPlan(t, "permission")
				transcript(t, sid)
				sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
				if out := clickPlan(t, planButton(button, choice, tok)); out != planNothingSent || len(sent()) != 0 {
					t.Fatalf("%q, keys %q", out, sent())
				}
			})
		}
	}
	t.Run("another plan answered", func(t *testing.T) {
		sid, button, tok := overwrittenPlan(t, "permission")
		writePlanTranscript(t, sid, "toolu_0")
		sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
		if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] || len(sent()) != 1 {
			t.Fatalf("%q, keys %q", out, sent())
		}
	})
}

// Nothing from the Console is typed between a click's look at the dialog and its key, and a click
// waits for a key of the Console that is on its way and then types nothing.
func TestPlanButtonAndConsoleKeysDoNotInterleave(t *testing.T) {
	console := map[string]func(t *testing.T) int{
		"Escape": func(t *testing.T) int { return postTurn(t, "planner", `{"op":"interrupt"}`).Code },
		"Down":   func(t *testing.T) int { return postInput(t, "planner", `{"keys":["Down"]}`).Code },
	}
	waitKeys := func(sent func() []string, n int) {
		t.Helper()
		for i := 0; len(sent()) < n; i++ {
			if i > 400 {
				t.Fatalf("keys %q, want %d", sent(), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	for key, press := range console {
		t.Run("click first, "+key, func(t *testing.T) {
			_, button, tok := overwrittenPlan(t, "permission")
			// The chat's key is held back just before it is typed.
			sent := tmuxScreen{screen: livePlanDialog(t), send: `[ "$key" != Enter ] || { touch held; while [ -e held ] && [ ! -e go ]; do sleep 0.01; done; }`}.install(t)
			bin := strings.SplitN(os.Getenv("PATH"), ":", 2)[0]
			out, code := make(chan string, 1), make(chan int, 1)
			go func() { out <- clickPlanAsync(planButton(button, "approve", tok)) }()
			for i := 0; ; i++ {
				if _, err := os.Stat(filepath.Join(bin, "held")); err == nil {
					break
				} else if i > 400 {
					t.Fatal("the click never reached its key")
				}
				time.Sleep(5 * time.Millisecond)
			}
			go func() { code <- press(t) }()
			time.Sleep(200 * time.Millisecond)
			if got := sent(); len(got) != 0 {
				t.Fatalf("typed before the click's key: %q", got)
			}
			if err := os.WriteFile(filepath.Join(bin, "go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if o, c := <-out, <-code; o != planSent["approve"] || c != 200 {
				t.Errorf("click %q, Console %d", o, c)
			}
			if got := sent(); len(got) != 2 || got[0] != "%3 Enter" || got[1] != "%3 "+key {
				t.Errorf("keys %q", got)
			}
		})
		t.Run(key+" first", func(t *testing.T) {
			_, button, tok := overwrittenPlan(t, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t), send: `[ "$key" != ` + key + ` ] || sleep 0.3`}.install(t)
			code := make(chan int, 1)
			go func() { code <- press(t) }()
			time.Sleep(100 * time.Millisecond)
			out := clickPlan(t, planButton(button, "approve", tok))
			if c := <-code; c != 200 || out != planNothingSent {
				t.Errorf("Console %d, click %q", c, out)
			}
			waitKeys(sent, 1)
			if got := sent(); len(got) != 1 || got[0] != "%3 "+key {
				t.Errorf("keys %q", got)
			}
		})
	}
}

// Console keys on their way keep a click out even when they started before the plan came, and they
// never hold up a stop.
func TestConsoleKeysStartedBeforeThePlan(t *testing.T) {
	for name, body := range map[string]string{"keys": `{"keys":["Down"]}`, "seq": `{"seq":[{"k":"Down"}]}`} {
		t.Run(name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			writePlanTranscript(t, sid)
			status.Persist(sid, "working")
			sent := tmuxScreen{screen: livePlanDialog(t), send: `[ "$key" != Down ] || { touch held; while [ ! -e go ]; do sleep 0.01; done; }`}.install(t)
			bin := strings.SplitN(os.Getenv("PATH"), ":", 2)[0]
			code := make(chan int, 1)
			go func() { code <- postInput(t, "planner", body).Code }()
			for i := 0; ; i++ {
				if _, err := os.Stat(filepath.Join(bin, "held")); err == nil {
					break
				} else if i > 400 {
					t.Fatal("the key never reached tmux")
				}
				time.Sleep(5 * time.Millisecond)
			}
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			overwritePlanState(t, sid, "permission")
			button := "af|pl|%|" + m.Name + "|"
			if out := clickPlan(t, planButton(button, "approve", tok)); out != planNothingSent || len(sent()) != 0 {
				t.Errorf("a click: %q, keys %q", out, sent())
			}
			start := time.Now()
			if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 1 || sent()[0] != "%3 Escape" || time.Since(start) > 5*time.Second {
				t.Errorf("a stop: %d %s after %v, keys %q", rec.Code, rec.Body, time.Since(start), sent())
			}
			if err := os.WriteFile(filepath.Join(bin, "go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if c := <-code; c != 200 {
				t.Errorf("the Console: %d", c)
			}
		})
	}
}

// clickPlanAsync is clickPlan for a goroutine of a test.
func clickPlanAsync(id string) string {
	pi, _ := bridge.ParseCustomID(id)
	out, _ := answerInteraction(pi)
	return out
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

// After a chat key, the Console's keys are refused only for the launched pane and only until the
// transcript has the plan's answer, whatever part of the dialog is on screen. A plan left over from a
// rejection stays pending while the session goes on, with the state of whatever came next, and then
// they are for something else.
func TestConsoleKeysPastALeftoverPlan(t *testing.T) {
	dialog, composer := livePlanDialog(t), "────────\n❯ \n────────\n"
	for name, c := range map[string]struct {
		after    tmuxScreen
		state    string
		answered bool
		refused  bool
	}{
		"answered, permission":            {tmuxScreen{screen: composer}, "permission", true, false},
		"answered, working":               {tmuxScreen{screen: composer}, "working", true, false},
		"another pane with its own plan":  {tmuxScreen{screen: dialog, split: true, capture: "cat screen"}, "permission", false, false},
		"idle":                            {tmuxScreen{screen: dialog}, "idle", false, false},
		"not answered":                    {tmuxScreen{screen: dialog}, "permission", false, true},
		"not answered, dialog cut off":    {tmuxScreen{screen: "  3. Tell Claude what to change\n"}, "permission", false, true},
		"not answered, pane not resolved": {tmuxScreen{screen: dialog, panes: "exit 1"}, "permission", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			sid, button, tok := overwrittenPlan(t, "permission")
			tmuxScreen{screen: dialog}.install(t)
			if out := clickPlan(t, planButton(button, "reject", tok)); out != planSent["reject"] {
				t.Fatalf("outcome %q", out)
			}
			if c.answered {
				writePlanTranscript(t, sid, "toolu_1")
			}
			for _, body := range []string{`{"keys":["Enter"]}`, `{"seq":[{"t":"1"}]}`} {
				status.Persist(sid, c.state) // an Enter before this one marked the session working
				sent := c.after.install(t)
				rec := postInput(t, "planner", body)
				if refused := rec.Code == 409; refused != c.refused || refused != (len(sent()) == 0) {
					t.Errorf("%s: %d %s, keys %q", body, rec.Code, rec.Body, sent())
				}
			}
		})
	}
}

// The key goes to the pane the session was launched in, whichever pane is active.
func TestPlanButtonInASplitWindow(t *testing.T) {
	_, button, tok := overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t), split: true}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] || len(sent()) != 1 || sent()[0] != "%3 Enter" {
		t.Fatalf("%q, keys %q", out, sent())
	}
}
