package sessionx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// composerFrame is the foot of a claude pane at its input box, as captured on 2.1.351 right after
// a plan was rejected with Escape.
const composerFrame = `  ⎿  Rejected Claude's plan:
─────────────────────────────────
❯ 
─────────────────────────────────
  ⏸ plan mode on (shift+tab to cycle)`

// dialogPane puts a fake tmux on PATH whose pane is whatever show was last given, and returns
// what was typed into it.
func dialogPane(t *testing.T) (log func() []string, show func(frame string)) {
	t.Helper()
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	keys := filepath.Join(dir, "keys.log")
	script := "#!/bin/sh\ncase \"$1\" in\n" +
		"  has-session) exit 0 ;;\n" +
		"  list-panes) printf '1 %%3\\n' ;;\n" +
		"  capture-pane) /bin/cat " + screen + " 2>/dev/null ;;\n" +
		"  load-buffer) /bin/cat >> " + keys + " ; echo >> " + keys + " ;;\n" +
		"  send-keys) echo \"$@\" >> " + keys + " ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	show = func(frame string) {
		if err := os.WriteFile(screen, []byte(frame), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	log = func() []string {
		b, _ := os.ReadFile(keys)
		return strings.FieldsFunc(string(b), func(r rune) bool { return r == '\n' })
	}
	return log, show
}

// recordRejection appends what claude 2.1.351 writes to its transcript for an Escape on a dialog.
func recordRejection(t *testing.T, sid, tool, call string, at time.Time) {
	t.Helper()
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := at.UTC().Format("2006-01-02T15:04:05.000Z")
	lines := `{"type":"assistant","timestamp":"` + ts + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + call + `","name":"` + tool + `","input":{}}]}}` + "\n" +
		`{"type":"user","timestamp":"` + ts + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + call + `","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected"}]}}` + "\n"
	f, err := os.OpenFile(filepath.Join(dir, sid+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(lines); err != nil {
		t.Fatal(err)
	}
}

// The chat reply that follows a rejected plan reaches the session with no Console open and before
// any pane self-heal. The permission prompt the dialog records about itself is covered too.
func TestReplyRightAfterAPlanRejectionIsDelivered(t *testing.T) {
	for _, prompted := range []bool{false, true} {
		m, sid := planFileEnv(t, "")
		keys, show := dialogPane(t)
		tok := raisePlan(t, sid, "# Plan", "toolu_1")
		if prompted {
			feedStatusHook(t, "permission", `{"session_id":"`+sid+`","notification_type":"permission_prompt","message":"plan"}`)
		} else {
			clickPlan(t, "af|pl|reject|"+m.Name+"|"+tok)
		}
		show(composerFrame)
		recordRejection(t, sid, "ExitPlanMode", "toolu_1", time.Now().Add(time.Second))

		if err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember}); err != nil {
			t.Fatalf("prompted=%v: reply refused: %v", prompted, err)
		}
		if got := strings.Join(keys(), "\n"); !strings.Contains(got, "use tabs instead") {
			t.Fatalf("prompted=%v: reply not typed:\n%s", prompted, got)
		}
		if _, ok := status.ReadPendingPlan(sid); ok {
			t.Errorf("prompted=%v: the rejected plan is still pending", prompted)
		}
	}
}

// A cancelled question is dropped the same way.
func TestPromptBlockerDropsACancelledQuestion(t *testing.T) {
	m, sid := planFileEnv(t, "")
	_, show := dialogPane(t)
	show(composerFrame)
	status.WritePendingQuestion(sid, json.RawMessage(`[{"question":"q"}]`))
	status.Persist(sid, "question")
	recordRejection(t, sid, "AskUserQuestion", "toolu_q", time.Now().Add(time.Second))
	if got := promptBlocker(m.Name); got != "" {
		t.Fatalf("promptBlocker = %q, want free", got)
	}
}

// Without both proofs the reply stays refused and nothing is typed: a typed Enter would approve.
func TestDismissedDialogNeedsBothProofs(t *testing.T) {
	dialog, err := os.ReadFile(filepath.Join("..", "tmuxx", "testdata", "footers", "modal_plan_approval.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		frame   string
		decided time.Duration // when the recorded decision landed, relative to the plan
	}{
		// The state is written before claude draws the dialog, so the composer can still show.
		{"composer drawn, the recorded decision is an earlier plan's", composerFrame, -time.Minute},
		// A dialog is up although the transcript has a newer decision.
		{"decision recorded, a dialog on screen", string(dialog), time.Second},
		{"pane unreadable", "", time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			keys, show := dialogPane(t)
			show(c.frame)
			raisePlan(t, sid, "# Plan", "toolu_2")
			at, ok := status.PendingPlanAt(sid)
			if !ok {
				t.Fatal("no pending plan")
			}
			recordRejection(t, sid, "ExitPlanMode", "toolu_1", at.Add(c.decided))

			err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember})
			if err != errInjectDecisionPending {
				t.Fatalf("inject = %v, want errInjectDecisionPending", err)
			}
			if got := keys(); len(got) != 0 {
				t.Fatalf("typed into an open dialog: %v", got)
			}
			if _, ok := status.ReadPendingPlan(sid); !ok {
				t.Error("the pending plan was dropped")
			}
		})
	}
}
