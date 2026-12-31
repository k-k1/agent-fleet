package sessionx

import (
	"context"
	"errors"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/bridge"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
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

// planCall and planResult are the transcript's records of a plan's call and of its answer.
func planCall(id string) string {
	return `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + id + `","name":"ExitPlanMode","input":{}}]}}` + "\n"
}

func planResult(id string) string {
	return `{"type":"user","timestamp":"2026-12-18T00:00:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":"rejected"}]}}` + "\n"
}

func writePlanTranscript(t *testing.T, sid string, records ...string) (path string) {
	t.Helper()
	path = filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p", sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"user","timestamp":"` + time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano) +
		`","message":{"role":"user","content":"plan it"}}` + "\n" + strings.Join(records, "")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// overwrittenPlan is a waiting plan whose state another hook has overwritten. It returns the prefix
// and the token of its button ids.
func overwrittenPlan(t *testing.T, state string) (sid, button, tok string) {
	t.Helper()
	m, sid := planFileEnv(t, "")
	writePlanTranscript(t, sid, planCall("toolu_1"))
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
					if code, body := postPlanRespond(t, "planner", `{"decision":"`+c+`"}`, nil); code != 409 || !strings.Contains(body, "plan_key_sent") {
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

				writePlanTranscript(t, sid, planCall("toolu_1"), planResult("toolu_1"), planCall("toolu_2"))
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

func TestPlanButtonWithDelayedCall(t *testing.T) {
	for choice, key := range map[string]string{"approve": "Enter", "reject": "Escape"} {
		t.Run(choice, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			writePlanTranscript(t, sid)
			tok := raisePlan(t, sid, "# Plan", "toolu_1")
			overwritePlanState(t, sid, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			if out := clickPlan(t, "af|pl|"+choice+"|"+m.Name+"|"+tok); out != planSent[choice] {
				t.Fatalf("outcome %q", out)
			}
			if got := sent(); len(got) != 1 || got[0] != "%3 "+key {
				t.Fatalf("keys sent: %q", got)
			}
		})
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
	writePlanTranscript(t, sid, planCall("toolu_1"), planResult("toolu_1"), planCall("toolu_2"))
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
// screen is not its own. Unless the transcript proves that it is, nothing is typed. What proves it is
// TestPlanCallState's.
func TestPlanButtonOfAPlanNoLongerOpen(t *testing.T) {
	for name, records := range map[string][]string{
		"answered":              {planCall("toolu_1"), planResult("toolu_1")},
		"answered, call absent": {planResult("toolu_1")},
		"unfinished transcript": {`{"type"`},
		"a later plan":          {planCall("toolu_1"), planCall("toolu_2")},
	} {
		for _, choice := range []string{"approve", "reject"} {
			t.Run(name+" "+choice, func(t *testing.T) {
				sid, button, tok := overwrittenPlan(t, "permission")
				writePlanTranscript(t, sid, records...)
				sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
				if out := clickPlan(t, planButton(button, choice, tok)); out != planNothingSent || len(sent()) != 0 {
					t.Fatalf("%q, keys %q", out, sent())
				}
			})
		}
	}
}

// A transcript that takes forever to read costs the click its key, not the stop.
func TestPlanButtonWithAHangingTranscript(t *testing.T) {
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	planKeyTimeout = time.Second
	sid, button, tok := overwrittenPlan(t, "permission")
	path := writePlanTranscript(t, sid)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil { // a read waits for a writer
		t.Fatal(err)
	}
	t.Cleanup(func() { // let the readers go
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	})
	defer func() {
		for i := 0; i < 20; i++ {
			if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	out := make(chan string, 1)
	go func() { out <- clickPlanAsync(planButton(button, "approve", tok)) }()
	time.Sleep(300 * time.Millisecond) // the click has the terminal
	start := time.Now()
	if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 1 || sent()[0] != "%3 Escape" || time.Since(start) > 5*time.Second {
		t.Errorf("a stop: %d %s after %v, keys %q", rec.Code, rec.Body, time.Since(start), sent())
	}
	if o := <-out; o != planNothingSent || len(sent()) != 1 {
		t.Errorf("the click: %q, keys %q", o, sent())
	}
	for range 2 {
		if o := clickPlan(t, planButton(button, "approve", tok)); o != planNothingSent || len(sent()) != 1 {
			t.Errorf("another click: %q, keys %q", o, sent())
		}
	}
	stacks := make([]byte, 1<<20)
	if n := strings.Count(string(stacks[:runtime.Stack(stacks, true)]), "claude.PlanCallState("); n != 1 {
		t.Errorf("%d transcript reads hang, want the first alone", n)
	}
}

// A record that takes forever to read costs the click its key, not a stop, whether of this session or
// of another.
func TestPlanButtonWithAHangingRecord(t *testing.T) {
	for _, ext := range []string{".keys", ".md"} {
		t.Run(ext, func(t *testing.T) { testPlanButtonWithAHangingRecord(t, ext) })
		t.Run(ext+" another session", func(t *testing.T) { testHangingRecordAndAnotherSession(t, ext) })
	}
}

// testHangingRecordAndAnotherSession gives the click a deadline that outlasts every wait below, so
// what it holds while it waits for the record is not given back before the test releases the record.
// A key of another session that needs any of it then cannot be noted in the meantime, and the bound
// on that is no measure of speed: it only has to outlast a file write on a busy host.
func testHangingRecordAndAnotherSession(t *testing.T, ext string) {
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	// Not endless: should the release below ever miss the read, the click still gives its locks back
	// to the tests after this one.
	planKeyTimeout = 2 * time.Minute
	sid, button, tok := overwrittenPlan(t, "permission")
	path := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+ext)
	_ = os.Remove(path)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	other := "another session" + ext
	forget := func() {
		planKeysMu.Lock()
		defer planKeysMu.Unlock()
		delete(planKeys, other)
	}
	forget() // a record already in memory would be neither read nor written
	t.Cleanup(forget)
	tmuxScreen{screen: livePlanDialog(t)}.install(t)

	var writer *os.File
	release := sync.OnceFunc(func() {
		if writer == nil { // the read may have arrived since the last try
			writer, _ = os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		}
		if err := os.Remove(path); err != nil { // or a later read waits for a writer that never comes
			t.Error(err)
		}
		_ = writer.Close()
	})
	var outcome string
	clicked := make(chan struct{})
	go func() {
		defer close(clicked)
		outcome = clickPlanAsync(planButton(button, "approve", tok))
	}()
	// Every way out of this test tries to let the read go and then waits for the click, which its
	// deadline ends at the latest: the next test must not meet its locks.
	defer func() {
		release()
		<-clicked
	}()

	// The open for writing succeeds once the click's read has the other end, and the read then
	// waits for as long as the writer stays open.
	for deadline := time.Now().Add(30 * time.Second); writer == nil; time.Sleep(5 * time.Millisecond) {
		f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err == nil {
			writer = f
		} else if !errors.Is(err, syscall.ENXIO) || time.Now().After(deadline) {
			t.Fatalf("the click never read the record: %v", err)
		}
	}

	noted := make(chan struct{})
	var kept status.PlanKeys
	var keptErr error
	go func() {
		defer close(noted)
		notePlanKey(context.Background(), other, "call:x", false)
		kept, keptErr = status.LoadPlanKeys(other)
	}()
	select {
	case <-noted:
		if keptErr != nil || kept.Console != "call:x" {
			t.Errorf("the key of another session is not on disk: %+v, %v", kept, keptErr)
		}
	case <-time.After(30 * time.Second):
		t.Error("another session is held up by the hanging record")
	}
	select {
	case <-clicked:
		t.Errorf("the click did not wait for the record: %q", outcome)
	default:
	}
	release()
	<-noted // whatever held it is given back now
}

func testPlanButtonWithAHangingRecord(t *testing.T, ext string) {
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	planKeyTimeout = time.Second
	sid, button, tok := overwrittenPlan(t, "permission")
	path := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+ext)
	kept, _ := os.ReadFile(path)
	_ = os.Remove(path)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { // let the reader go
		for i := 0; i < 20; i++ {
			if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	defer release()
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	out := make(chan string, 1)
	go func() { out <- clickPlanAsync(planButton(button, "approve", tok)) }()
	time.Sleep(300 * time.Millisecond) // the click has the terminal
	start := time.Now()
	if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 1 || sent()[0] != "%3 Escape" || time.Since(start) > 5*time.Second {
		t.Errorf("a stop: %d %s after %v, keys %q", rec.Code, rec.Body, time.Since(start), sent())
	}
	if o := <-out; o != planNothingSent || len(sent()) != 1 {
		t.Errorf("the click: %q, keys %q", o, sent())
	}
	// The stop itself is remembered, and that a chat key may have gone out.
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 409 || len(sent()) != 1 {
		t.Errorf("Enter: %d, keys %q", rec.Code, sent())
	}

	// The disk answers again, and the stop still counts against the chat.
	release()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if kept != nil {
		if err := os.WriteFile(path, kept, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if o := clickPlan(t, planButton(button, "approve", tok)); o != planNothingSent || len(sent()) != 1 {
		t.Errorf("a click after the stop: %q, keys %q", o, sent())
	}
}

// Nothing from the Console is typed between a click's look at the dialog and its key, and a click
// waits for a key of the Console that is on its way and then types nothing.
func TestPlanButtonAndConsoleKeysDoNotInterleave(t *testing.T) {
	// The order is set by holding one side's key at the fake tmux, never by how fast either side is,
	// so the click must not run out of time on its own while a key is held.
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	planKeyTimeout = time.Minute
	console := map[string]func(t *testing.T) int{
		"Escape": func(t *testing.T) int { return postTurn(t, "planner", `{"op":"interrupt"}`).Code },
		"Down":   func(t *testing.T) int { return postInput(t, "planner", `{"keys":["Down"]}`).Code },
	}
	// hold installs a fake tmux that holds key back just before it is typed. held returns once the
	// key is there, and release lets it go. The two sides run in calls: however the test ends, the
	// key is let go and both are waited for, so that neither runs on into the next test.
	hold := func(t *testing.T, key string) (sent func() []string, calls *sync.WaitGroup, held, release func()) {
		t.Helper()
		sent = tmuxScreen{screen: livePlanDialog(t), send: `[ "$key" != ` + key + ` ] || { touch held; while [ -e held ] && [ ! -e go ]; do sleep 0.01; done; }`}.install(t)
		bin := strings.SplitN(os.Getenv("PATH"), ":", 2)[0]
		calls = new(sync.WaitGroup)
		t.Cleanup(func() { // before the removal of the fake and of the test's home
			_ = os.WriteFile(filepath.Join(bin, "go"), nil, 0o600)
			calls.Wait()
		})
		held = func() {
			t.Helper()
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(bin, "held")); err == nil {
					return
				} else if time.Now().After(deadline) {
					t.Fatalf("%s never reached tmux", key)
				}
			}
		}
		release = func() {
			t.Helper()
			if err := os.WriteFile(filepath.Join(bin, "go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return sent, calls, held, release
	}
	for key, press := range console {
		t.Run("click first, "+key, func(t *testing.T) {
			_, button, tok := overwrittenPlan(t, "permission")
			sent, calls, held, release := hold(t, "Enter")
			out, code := make(chan string, 1), make(chan int, 1)
			calls.Go(func() { out <- clickPlanAsync(planButton(button, "approve", tok)) })
			held()
			calls.Go(func() { code <- press(t) })
			time.Sleep(200 * time.Millisecond)
			if got := sent(); len(got) != 0 {
				t.Fatalf("typed before the click's key: %q", got)
			}
			release()
			if o, c := <-out, <-code; o != planSent["approve"] || c != 200 {
				t.Errorf("click %q, Console %d", o, c)
			}
			if got := sent(); len(got) != 2 || got[0] != "%3 Enter" || got[1] != "%3 "+key {
				t.Errorf("keys %q", got)
			}
		})
		t.Run(key+" first", func(t *testing.T) {
			sid, button, tok := overwrittenPlan(t, "permission")
			sent, calls, held, release := hold(t, key)
			out, code := make(chan string, 1), make(chan int, 1)
			calls.Go(func() { code <- press(t) })
			held()
			// The record of the key is forgotten, so that only the locks keep the click out: /input
			// notes a key before it types it, and the note alone would refuse the click.
			setPlanKeys(t.Context(), sid, func(k *status.PlanKeys) { *k = status.PlanKeys{} })
			calls.Go(func() { out <- clickPlanAsync(planButton(button, "approve", tok)) })
			// The key is let go only once the click has met it, however long the click takes to get
			// there: once it is out, its record refuses the click with or without the locks. A click
			// behind a stop queues for the terminal; behind a raw key it returns at once.
			clicked, returned := "", false
			for deadline := time.Now().Add(30 * time.Second); !returned && !terminalQueued("planner"); {
				select {
				case clicked = <-out:
					returned = true
				case <-time.After(5 * time.Millisecond):
					if time.Now().After(deadline) {
						t.Fatal("the click neither returned nor waited for the terminal")
					}
				}
			}
			if got := sent(); len(got) != 0 {
				t.Fatalf("typed while the Console's key was on its way: %q", got)
			}
			release()
			if !returned {
				clicked = <-out
			}
			if c := <-code; c != 200 || clicked != planNothingSent {
				t.Errorf("Console %d, click %q", c, clicked)
			}
			if got := sent(); len(got) != 1 || got[0] != "%3 "+key {
				t.Errorf("keys %q", got)
			}
		})
	}
}

// terminalQueued reports whether somebody waits for the session's terminal lock behind its holder.
func terminalQueued(name string) bool {
	terminalLocks.mu.Lock()
	defer terminalLocks.mu.Unlock()
	l := terminalLocks.m[name]
	return l != nil && l.refs > 1
}

// Console keys on their way keep a click out even when they started before the plan came, and they
// never hold up a stop.
func TestConsoleKeysStartedBeforeThePlan(t *testing.T) {
	for name, body := range map[string]string{"keys": `{"keys":["Down"]}`, "seq": `{"seq":[{"k":"Down"}]}`} {
		t.Run(name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			writePlanTranscript(t, sid, planCall("toolu_1"))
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

// A plan that came while the Console's keys were on their way may have got them, so once they are out
// the chat types nothing for it either.
func TestPlanButtonAfterKeysStartedBeforeThePlan(t *testing.T) {
	for name, body := range map[string]string{"keys": `{"keys":["Enter"]}`, "seq": `{"seq":[{"k":"Down"},{"k":"Enter"}]}`, "stop": `{"op":"interrupt"}`} {
		t.Run(name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			writePlanTranscript(t, sid, planCall("toolu_1"))
			status.Persist(sid, "working")
			sent := tmuxScreen{screen: livePlanDialog(t), send: `[ "$key" = Down ] || { touch held; while [ ! -e go ]; do sleep 0.01; done; }`}.install(t)
			bin := strings.SplitN(os.Getenv("PATH"), ":", 2)[0]
			code := make(chan int, 1)
			go func() {
				if name == "stop" {
					code <- postTurn(t, "planner", body).Code
				} else {
					code <- postInput(t, "planner", body).Code
				}
			}()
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
			if err := os.WriteFile(filepath.Join(bin, "go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if c := <-code; c != 200 {
				t.Fatalf("the Console: %d", c)
			}
			before := len(sent())
			if out := clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok); out != planNothingSent || len(sent()) != before {
				t.Errorf("a click: %q, keys %q", out, sent())
			}
		})
	}
}

// One record that cannot be read does not pass for "no plan waits" or "no key was sent": a deciding
// key after a chat key is still refused, a stop goes out, and a Console key noted meanwhile keeps the
// chat from typing.
func TestPlanKeysWithAnUnreadableRecord(t *testing.T) {
	plan := func(sid string) string { return filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md") }
	state := func(sid string) string { return filepath.Join(paths.AgentStateDir(), "session-status", sid+".json") }
	for name, c := range map[string]struct {
		path    func(sid string) string
		missing bool
	}{
		"pending plan":          {plan, false},
		"state":                 {state, false},
		"pending plan, missing": {plan, true},
		"state, missing":        {state, true},
	} {
		t.Run(name, func(t *testing.T) {
			// breakRecord makes the file unreadable, for root too, until mend.
			breakRecord := func(sid string) (mend func()) {
				p := c.path(sid)
				if err := os.Rename(p, p+".kept"); err != nil {
					t.Fatal(err)
				}
				if !c.missing {
					if err := os.Mkdir(p, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				return func() {
					if err := os.RemoveAll(p); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(p+".kept", p); err != nil {
						t.Fatal(err)
					}
				}
			}
			sid, button, tok := overwrittenPlan(t, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] {
				t.Fatalf("outcome %q", out)
			}
			mend := breakRecord(sid)
			if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 409 || len(sent()) != 1 {
				t.Errorf("the Console: %d %s, keys %q", rec.Code, rec.Body, sent())
			}
			if code, body := postPlanRespond(t, "planner", `{"decision":"reject"}`, nil); code != 409 || len(sent()) != 1 {
				t.Errorf("/plan-respond: %d %s, keys %q", code, body, sent())
			}
			if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 2 {
				t.Errorf("a stop: %d %s, keys %q", rec.Code, rec.Body, sent())
			}
			mend()
			if out := clickPlan(t, planButton(button, "reject", tok)); out != planChatSent || len(sent()) != 2 {
				t.Errorf("a second click: %q, keys %q", out, sent())
			}

			// The plan comes back as it was, or written again with the same call id and a newer time.
			for _, again := range []string{"restored", "written again"} {
				sid, button, tok = overwrittenPlan(t, "permission")
				sent = tmuxScreen{screen: livePlanDialog(t)}.install(t)
				mend = breakRecord(sid)
				if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 1 {
					t.Fatalf("%s: the Console without a chat key: %d %s, keys %q", again, rec.Code, rec.Body, sent())
				}
				mend()
				if again == "written again" {
					now := time.Now().Add(time.Second)
					if err := os.Chtimes(plan(sid), now, now); err != nil {
						t.Fatal(err)
					}
				}
				overwritePlanState(t, sid, "permission")
				if out := clickPlan(t, planButton(button, "reject", tok)); out != planNothingSent || len(sent()) != 1 {
					t.Errorf("%s: a click after a Console key: %q, keys %q", again, out, sent())
				}
			}
		})
	}
}

// A Console key typed at a dialog whose pending record was missing belongs to the plan the Agent
// last read. That plan written again passes no chat button, whatever its newer time says; another
// plan does, and so does the same one when the key was typed in a state with no dialog.
func TestPlanButtonAfterAKeyToADialogWithoutARecord(t *testing.T) {
	for name, c := range map[string]struct {
		state string
		again string // the call id of the plan that comes back
		want  string
	}{
		"the same plan written again":  {"permission", "toolu_1", planNothingSent},
		"another plan":                 {"permission", "toolu_2", planSent["approve"]},
		"the same plan, key in a turn": {"working", "toolu_1", planSent["approve"]},
	} {
		t.Run(name, func(t *testing.T) {
			sid, _, _ := overwrittenPlan(t, c.state)
			record := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md")
			if err := os.Remove(record); err != nil {
				t.Fatal(err)
			}
			sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
			if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 1 {
				t.Fatalf("the Console: %d %s, keys %q", rec.Code, rec.Body, sent())
			}
			time.Sleep(20 * time.Millisecond)
			writePlanTranscript(t, sid, planCall("toolu_1"), planCall(c.again))
			tok := raisePlan(t, sid, "# Plan", c.again)
			overwritePlanState(t, sid, "permission")
			if out := clickPlan(t, planButton("af|pl|%|planner|", "approve", tok)); out != c.want {
				t.Errorf("the click: %q, want %q, keys %q", out, c.want, sent())
			}
		})
	}
}

// What the keys are tied to is kept, in order, and not moved back by an older key.
func TestUnnamedKeysKeepTheirPlans(t *testing.T) {
	const sid = "unnamed-plans"
	t.Cleanup(func() {
		planKeysMu.Lock()
		delete(planKeys, sid)
		planKeysMu.Unlock()
	})
	now := time.Now()
	noteUnnamedPlanKey(sid, now, "call:a")
	noteUnnamedPlanKey(sid, now.Add(-time.Second), "call:b")
	noteUnnamedPlanKey(sid, now.Add(time.Second), "") // a key tied to none keeps the others
	noteUnnamedPlanKey(sid, now.Add(2*time.Second), "call:a")
	planKeysMu.Lock()
	got := slices.Clone(planKeys[sid].unnamedPlans)
	at := planKeys[sid].unnamedAt
	planKeysMu.Unlock()
	if !slices.Equal(got, []string{"call:a", "call:b"}) || !at.Equal(now.Add(2*time.Second)) {
		t.Errorf("plans %q, at %v", got, at)
	}
	for i := 0; i < 2*maxUnnamedPlans; i++ {
		noteUnnamedPlanKey(sid, now, "call:"+strconv.Itoa(i))
	}
	planKeysMu.Lock()
	n, last := len(planKeys[sid].unnamedPlans), planKeys[sid].unnamedPlans
	planKeysMu.Unlock()
	if n != maxUnnamedPlans || last[n-1] != "call:"+strconv.Itoa(2*maxUnnamedPlans-1) {
		t.Errorf("%d plans kept: %q", n, last)
	}
}

// Without the session's meta it cannot be told whether a plan waits. The session gate refuses such a
// request first; this is for a read that fails after it.
func TestHoldForPlanKeysWithAnUnreadableMeta(t *testing.T) {
	planFileEnv(t, "")
	if err := os.WriteFile(session.MetaPath("planner"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if _, _, ok := holdForPlanKeys(rec, "planner", "%3", true, true); ok || rec.Code != 503 {
		t.Errorf("a deciding key: %v, %d", ok, rec.Code)
	}
	_, release, ok := holdForPlanKeys(httptest.NewRecorder(), "planner", "%3", false, false)
	if !ok {
		t.Fatal("another key was refused")
	}
	release()
	if !planKeyGate("planner").TryLock() {
		t.Fatal("the gate is still held")
	}
	planKeyGate("planner").Unlock()
}

// /plan-respond checks the state with one read of the plan and names it with another: the second
// failing alone must not hide the chat's key.
func TestPendingPlanUnreadable(t *testing.T) {
	_, sid := planFileEnv(t, "")
	if id := pendingPlan(sid); id != "" {
		t.Errorf("no record: %q", id)
	}
	if err := os.MkdirAll(filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md"), 0o700); err != nil {
		t.Fatal(err)
	}
	if id := pendingPlan(sid); id != unknownPlan {
		t.Errorf("an unreadable record: %q", id)
	}
	ctx := t.Context()
	if ok, _ := claimChatPlanKey(ctx, sid, "call:a"); !ok {
		t.Fatal("no claim")
	}
	here := func(context.Context) bool { return false }
	writePlanTranscript(t, sid, planCall("a"))
	for id, want := range map[string]bool{"call:a": true, unknownPlan: true, "": true, "call:b": false} {
		if got := chatKeyStillOut(ctx, sid, id, here); got != want {
			t.Errorf("for the pending plan %q: %v, want %v", id, got, want)
		}
	}
	if chatKeyStillOut(ctx, sid, "call:a", func(context.Context) bool { return true }) {
		t.Error("keys for another pane are held")
	}
	// It is the plan of the chat's key that has to be closed, and then the key is forgotten.
	writePlanTranscript(t, sid, planCall("a"), planResult("a"))
	if chatKeyStillOut(ctx, sid, unknownPlan, here) {
		t.Error("a closed plan still holds the Console's keys")
	}
	if k, known := loadPlanKeys(ctx, sid); !known || k.Chat != "" {
		t.Errorf("the key is not forgotten: %+v, %v", k, known)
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

// Keys for a pane beside the launched one say nothing about the plan, which the chat can still decide.
func TestPlanButtonAfterKeysForAnotherPane(t *testing.T) {
	_, button, tok := overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t), split: true}.install(t)
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 1 || sent()[0] != "%9 Enter" {
		t.Fatalf("the Console: %d, keys %q", rec.Code, sent())
	}
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] || len(sent()) != 2 {
		t.Errorf("%q, keys %q", out, sent())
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
		"answered, permission":                    {tmuxScreen{screen: composer}, "permission", true, false},
		"answered, working":                       {tmuxScreen{screen: composer}, "working", true, false},
		"another pane, copy mode in the launched": {tmuxScreen{screen: dialog, split: true, panes: "sed 's/^%3 0/%3 1/' launched"}, "permission", false, false},
		"another pane with its own plan":          {tmuxScreen{screen: dialog, split: true, capture: "cat screen"}, "permission", false, false},
		"idle":                                    {tmuxScreen{screen: dialog}, "idle", false, false},
		"not answered":                            {tmuxScreen{screen: dialog}, "permission", false, true},
		"not answered, dialog cut off":            {tmuxScreen{screen: "  3. Tell Claude what to change\n"}, "permission", false, true},
		"not answered, pane not resolved":         {tmuxScreen{screen: dialog, panes: "exit 1"}, "permission", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			sid, button, tok := overwrittenPlan(t, "permission")
			tmuxScreen{screen: dialog}.install(t)
			if out := clickPlan(t, planButton(button, "reject", tok)); out != planSent["reject"] {
				t.Fatalf("outcome %q", out)
			}
			if c.answered {
				writePlanTranscript(t, sid, planCall("toolu_1"), planResult("toolu_1"))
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

// A stop goes to the active pane. One for a pane beside the launched one says nothing about the plan
// in the launched pane, so the chat can still decide it; a stop for the launched pane itself counts.
func TestPlanButtonAfterAStopForAnotherPane(t *testing.T) {
	for name, c := range map[string]struct {
		split   bool
		stopped string // where the stop went
		out     string
		keys    int
	}{
		"another pane":  {true, "%9 Escape", planSent["approve"], 2},
		"launched pane": {false, "%3 Escape", planNothingSent, 1},
	} {
		t.Run(name, func(t *testing.T) {
			_, button, tok := overwrittenPlan(t, "permission")
			sent := tmuxScreen{screen: livePlanDialog(t), split: c.split}.install(t)
			if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 1 || sent()[0] != c.stopped {
				t.Fatalf("the stop: %d %s, keys %q", rec.Code, rec.Body, sent())
			}
			if out := clickPlan(t, planButton(button, "approve", tok)); out != c.out || len(sent()) != c.keys {
				t.Errorf("the click: %q, keys %q", out, sent())
			}
		})
	}
}

// A stop for another pane is no key for the plan, also while the plan's record is not yet on file: a
// record written before the stop but published after it is the launched plan's still.
func TestPlanButtonAfterAStopForAnotherPaneBeforeTheRecordIsPublished(t *testing.T) {
	for name, split := range map[string]bool{"another pane": true, "launched pane": false} {
		t.Run(name, func(t *testing.T) {
			sid, button, tok := overwrittenPlan(t, "permission")
			record := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md")
			aside := record + ".aside"
			if err := os.Rename(record, aside); err != nil { // the mtime stays with the file
				t.Fatal(err)
			}
			sent := tmuxScreen{screen: livePlanDialog(t), split: split}.install(t)
			if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 1 {
				t.Fatalf("the stop: %d %s, keys %q", rec.Code, rec.Body, sent())
			}
			if err := os.Rename(aside, record); err != nil {
				t.Fatal(err)
			}
			want, keys := planSent["approve"], 2
			if !split {
				want, keys = planNothingSent, 1
			}
			if out := clickPlan(t, planButton(button, "approve", tok)); out != want || len(sent()) != keys {
				t.Errorf("the click: %q, keys %q", out, sent())
			}
		})
	}
}

// The disk accesses and the pane lookup of a stop's note share one deadline, so that a stop holds
// the terminal for no more than planNoteWait for them. The session's file slot is held, so that
// every access waits out its context, and the clock is synctest's: a wait with a deadline of its own
// that starts later makes the note longer, and the host's load does not. The record of the session's
// keys is read while it is not yet in memory and written once it is, so both cases run.
func TestStopNoteSharesOneDeadline(t *testing.T) {
	for name, loaded := range map[string]bool{"keys to read": false, "keys to write": true} {
		t.Run(name, func(t *testing.T) {
			sid, _, _ := overwrittenPlan(t, "permission")
			meta, ok := session.ReadMeta("planner")
			if !ok {
				t.Fatal("no meta")
			}
			planKeysMu.Lock()
			planKeys[sid] = planKeyState{loaded: loaded}
			planKeysMu.Unlock()
			synctest.Test(t, func(t *testing.T) {
				slot := make(chan struct{}, 1) // made in the bubble, or a wait for it does not move the clock
				slot <- struct{}{}             // an access that hangs
				planIOSlots.Store(sid, slot)
				defer planIOSlots.Delete(sid)
				looked := make(chan struct{}, 1)
				lookup := boundedLookup(func(ctx context.Context) bool { // hangs for all the time it is given
					looked <- struct{}{}
					<-ctx.Done()
					return false
				})
				start := time.Now()
				noteWaitingPlanKey(meta, lookup, true, true, false) // as the stop calls it
				if took := time.Since(start); took != planNoteWait {
					t.Errorf("the note took %v, want one deadline of %v", took, planNoteWait)
				}
				synctest.Wait()
				if len(looked) != 1 {
					t.Error("the note did not look for the launched pane")
				}
				planKeysMu.Lock()
				kept := planKeys[sid].Console
				planKeysMu.Unlock()
				if kept != unknownPlan {
					t.Errorf("noted the key for %q, want any plan", kept)
				}
			})
		})
	}
}

// What a stop waits for of its pane lookup ends with the deadline, also when the lookup does not come
// back then: tmux's child can keep the output pipe open after the client is killed.
func TestStopDoesNotWaitForAPaneLookupPastTheDeadline(t *testing.T) {
	_, _, _ = overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t)}.install(t)
	// The lookup is held until the test ends, so a stop that answers did not wait for it. Timing
	// the stop instead would time its disk writes too, which a busy host stretches without bound.
	entered, release := make(chan time.Duration, 1), make(chan struct{}) // what was left of its deadline
	prev := findLaunchPane
	findLaunchPane = func(ctx context.Context, _ string) (tmuxx.LaunchPane, bool) {
		left := time.Duration(math.MaxInt64) // no deadline
		if deadline, ok := ctx.Deadline(); ok {
			left = time.Until(deadline)
		}
		select {
		case entered <- left:
		default:
		}
		<-release
		return tmuxx.LaunchPane{}, false
	}
	var stop sync.WaitGroup
	t.Cleanup(func() { close(release); stop.Wait(); findLaunchPane = prev })
	answer := make(chan *httptest.ResponseRecorder, 1)
	stop.Add(1)
	go func() { defer stop.Done(); answer <- postTurn(t, "planner", `{"op":"interrupt"}`) }()
	select {
	case rec := <-answer:
		if rec.Code != 200 || len(sent()) != 1 {
			t.Fatalf("the stop: %d %s, keys %q", rec.Code, rec.Body, sent())
		}
	case <-time.After(time.Minute):
		t.Fatal("the stop waits for its pane lookup")
	}
	select {
	case left := <-entered:
		if left > planNoteWait/4 {
			t.Errorf("the stop gave its pane lookup %v, more than %v", left, planNoteWait/4)
		}
	case <-time.After(time.Minute):
		t.Fatal("the stop did not look for the launched pane")
	}
}

// boundedLookup stops waiting when its share of the deadline is over, on a clock no load moves.
func TestBoundedLookupStopsWaitingAtItsDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		start := time.Now()
		if boundedLookup(func(context.Context) bool { <-release; return true })(context.Background()) {
			t.Error("a lookup that did not answer counted as an answer")
		}
		if took := time.Since(start); took != planNoteWait/4 {
			t.Errorf("waited %v, want %v", took, planNoteWait/4)
		}
	})
}

// The context a note gives its lookup ends within planNoteWait, and the stop's lookup is bounded
// again to a part of what is left of it.
func TestNoteDeadlinesReachTheLookup(t *testing.T) {
	_, _, _ = overwrittenPlan(t, "permission")
	meta, _ := session.ReadMeta("planner")
	type seen struct {
		entered, deadline time.Time
		hasDeadline       bool
	}
	got := make(chan seen, 4)
	look := func(ctx context.Context) bool {
		deadline, hasDeadline := ctx.Deadline()
		select {
		case got <- seen{entered: time.Now(), deadline: deadline, hasDeadline: hasDeadline}:
		default:
		}
		return false
	}
	next := func(what string) seen {
		t.Helper()
		select {
		case s := <-got:
			if !s.hasDeadline {
				t.Fatalf("%s: the lookup was given no deadline", what)
			}
			return s
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the lookup was not reached", what)
			return seen{}
		}
	}
	const slack = 50 * time.Millisecond
	noteWaitingPlanKey(meta, look, true, true, false)
	if s := next("the note"); s.deadline.Sub(s.entered) > planNoteWait+slack {
		t.Errorf("the note gave its lookup %v, more than %v", s.deadline.Sub(s.entered), planNoteWait)
	}
	noteWaitingPlanKey(meta, boundedLookup(look), true, true, false)
	if s := next("the stop"); s.deadline.Sub(s.entered) > planNoteWait/4+slack {
		t.Errorf("the stop gave its lookup %v, more than %v", s.deadline.Sub(s.entered), planNoteWait/4)
	}
	outer, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	od, _ := outer.Deadline()
	boundedLookup(look)(outer)
	if s := next("a short context"); s.deadline.After(od) {
		t.Errorf("the lookup was given more time than the context it came from")
	}
}

// A pane lookup that answers late, still within raw keys' own window, is used for them: the plan
// that was published while they were typed is not theirs when they went to another pane.
func TestPlanButtonAfterKeysForAnotherPaneWithASlowLookup(t *testing.T) {
	sid, button, tok := overwrittenPlan(t, "permission")
	record := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md")
	aside := record + ".aside"
	if err := os.Rename(record, aside); err != nil {
		t.Fatal(err)
	}
	publish := "[ ! -e " + aside + " ] || { mv " + aside + " " + record + "; touch " + record + "; }"
	sent := tmuxScreen{screen: livePlanDialog(t), split: true, panes: "sleep 0.5; cat launched", send: publish}.install(t)
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 1 || sent()[0] != "%9 Enter" {
		t.Fatalf("the Console: %d %s, keys %q", rec.Code, rec.Body, sent())
	}
	sent = tmuxScreen{screen: livePlanDialog(t), split: true}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] || len(sent()) != 1 {
		t.Errorf("the click: %q, keys %q", out, sent())
	}
}

// A result that arrives together with the deadline is a given-up one: it is taken back in its slot.
func TestSettleIOWithTheResultAndTheDeadlineTogether(t *testing.T) {
	for i := 0; i < 50; i++ {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		res, kept := make(chan int, 1), make(chan bool, 1)
		res <- 1
		if _, ok := settleIO(ctx, res, kept); ok || <-kept {
			t.Fatalf("round %d: a result that came with the deadline was kept", i)
		}
	}
	res, kept := make(chan int, 1), make(chan bool, 1)
	res <- 1
	if v, ok := settleIO(t.Context(), res, kept); !ok || v != 1 || !<-kept {
		t.Error("a result in time was not kept")
	}
}

// Keys with no record on file mark the next plan by the time of the latest of them, whichever is
// noted last.
func TestUnnamedKeyTimeOnlyMovesForward(t *testing.T) {
	const sid = "unnamed-time"
	t.Cleanup(func() {
		planKeysMu.Lock()
		delete(planKeys, sid)
		planKeysMu.Unlock()
	})
	later := time.Now()
	noteUnnamedPlanKey(sid, later, "")
	noteUnnamedPlanKey(sid, later.Add(-time.Second), "")
	planKeysMu.Lock()
	got := planKeys[sid].unnamedAt
	planKeysMu.Unlock()
	if !got.Equal(later) {
		t.Errorf("unnamedAt %v, want %v", got, later)
	}
}

// A pane lookup that hangs takes only a part of a stop's deadline: the stop still counts against the
// plan that waits, and that is on disk, for an Agent that restarts.
func TestStopNoteIsRecordedWhenThePaneLookupHangs(t *testing.T) {
	_, button, tok := overwrittenPlan(t, "permission")
	sent := tmuxScreen{screen: livePlanDialog(t), panes: "exec sleep 20"}.install(t)
	start := time.Now()
	if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 1 {
		t.Fatalf("the stop: %d %s, keys %q", rec.Code, rec.Body, sent())
	}
	if took := time.Since(start); took > planNoteWait+planNoteWait/2 {
		t.Errorf("the stop took %v", took)
	}
	planKeysMu.Lock() // an Agent that restarted
	clear(planKeys)
	planKeysMu.Unlock()
	sent = tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planNothingSent || len(sent()) != 0 {
		t.Errorf("a click after the stop: %q, keys %q", out, sent())
	}
}

// A plan that is first published while a stop looks for the launched pane is newer than the stop's
// key, and its button passes. Its hook has not run yet when the stop is typed, so the state is still
// the turn's: no dialog can be up for the key to meet.
//
// The fake lookup publishes the plan in two steps, the move and then a new file time, and a stop
// kills its lookup after a quarter of planNoteWait. A loaded host overruns the default between the
// two, which leaves a record older than the key and a refused click, so the window is raised here.
// The sleep keeps the new time after the key's: file times come from a coarser clock than time.Now.
func TestPlanButtonOfAPlanPublishedDuringAStop(t *testing.T) {
	old := planNoteWait
	t.Cleanup(func() { planNoteWait = old })
	planNoteWait = time.Minute
	sid, button, tok := overwrittenPlan(t, "working")
	record := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md")
	aside := record + ".aside"
	if err := os.Rename(record, aside); err != nil {
		t.Fatal(err)
	}
	publish := "sleep 0.1; mv " + aside + " " + record + "; touch " + record + "; cat launched"
	sent := tmuxScreen{screen: livePlanDialog(t), panes: publish}.install(t)
	if rec := postTurn(t, "planner", `{"op":"interrupt"}`); rec.Code != 200 || len(sent()) != 1 {
		t.Fatalf("the stop: %d %s, keys %q", rec.Code, rec.Body, sent())
	}
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("the plan was not published during the stop: %v", err)
	}
	sent = tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] || len(sent()) != 1 {
		t.Errorf("the click: %q, keys %q", out, sent())
	}
}

// Raw keys for another pane pass after a chat key even when the plan's record cannot be read: their
// lookup of the launched pane has a window of its own, which the read does not use up.
func TestConsoleKeysForAnotherPaneWithAHangingRecord(t *testing.T) {
	old := planKeyTimeout
	t.Cleanup(func() { planKeyTimeout = old })
	planKeyTimeout = time.Second
	sid, button, tok := overwrittenPlan(t, "permission")
	tmuxScreen{screen: livePlanDialog(t)}.install(t)
	if out := clickPlan(t, planButton(button, "approve", tok)); out != planSent["approve"] {
		t.Fatalf("the click: %q", out)
	}
	path := filepath.Join(paths.AgentStateDir(), "pending-plan", sid+".md")
	_ = os.Remove(path)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		for i := 0; i < 20; i++ {
			if f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				f.Close()
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	defer release()
	sent := tmuxScreen{screen: livePlanDialog(t), split: true}.install(t)
	if rec := postInput(t, "planner", `{"keys":["Enter"]}`); rec.Code != 200 || len(sent()) != 1 || sent()[0] != "%9 Enter" {
		t.Errorf("Enter for the other pane: %d %s, keys %q", rec.Code, rec.Body, sent())
	}
}

// A reservation whose write finished after the click gave up on it is taken back, whether the write
// was held back before it began or after it was done, so that a restarted Agent does not read the
// plan as answered from the chat. A click that follows, for the same plan or another, is not undone
// by it: the take-back runs in the late write's own slot, before any later access.
func TestChatPlanKeyWrittenAfterTheClaimGaveUp(t *testing.T) {
	for _, after := range []bool{false, true} {
		for _, again := range []string{"", "call:toolu_1", "call:toolu_2"} {
			name := map[bool]string{false: "held before the write", true: "held after the write"}[after] + ", then " + again
			t.Run(name, func(t *testing.T) {
				sid, _, _ := overwrittenPlan(t, "permission")
				entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
				wrote := false
				slow := func(sid string, k status.PlanKeys) error {
					defer close(returned)
					if !after {
						close(entered)
						<-release
					}
					err := status.WritePlanKeys(sid, k)
					wrote = err == nil
					if after {
						close(entered)
						<-release
					}
					return err
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				claimed := make(chan bool, 1)
				go func() {
					ok, _ := claimPlanKeyWith(ctx, sid, "call:toolu_1", slow)
					claimed <- ok
				}()
				select {
				case <-entered:
				case <-time.After(10 * time.Second):
					t.Fatal("the write never began")
				}
				cancel() // the deadline passes with the write unfinished
				if ok := <-claimed; ok {
					t.Fatal("a claim that outlasted its deadline")
				}
				var next chan bool
				if again != "" {
					next = make(chan bool, 1)
					go func() { // behind the slot that the late write holds
						ok, _ := claimChatPlanKey(t.Context(), sid, again)
						next <- ok
					}()
					time.Sleep(100 * time.Millisecond)
				}
				close(release)
				<-returned
				if !wrote {
					t.Fatal("the held write did not complete")
				}
				want := ""
				if again != "" {
					if !<-next {
						t.Fatal("the next claim failed")
					}
					want = again
				}
				// The slot is free once the take-back has run.
				if _, ok := planIO(t.Context(), sid, func() struct{} { return struct{}{} }); !ok {
					t.Fatal("the slot stayed taken")
				}
				if k, err := status.LoadPlanKeys(sid); err != nil || k.Chat != want {
					t.Errorf("on disk: %+v, %v; want the chat key %q", k, err, want)
				}
			})
		}
	}
}
