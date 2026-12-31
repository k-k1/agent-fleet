package sessionx

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// composerFrame is the foot of a claude pane at its input box, as captured on 2.1.351 right after
// a plan was rejected with Escape.
const composerFrame = `  ⎿  Rejected Claude's plan:
────────────────────────────────────────
❯ 
────────────────────────────────────────
  ⏸ plan mode on (shift+tab to cycle)`

// dialogPane puts a fake tmux on PATH whose pane is whatever show was last given. log returns
// the keys and pasted text it took, in order.
func dialogPane(t *testing.T) (log func() []string, show func(frame string)) {
	t.Helper()
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	keys := filepath.Join(dir, "keys.log")
	left := filepath.Join(dir, "left") // with left.broken beside it, tmux takes and answers no option
	peer := filepath.Join(dir, "peer")
	script := "#!/bin/sh\ncase \"$*\" in\n" +
		"  set-option*" + peerLeftOption + "*) echo \"$6\" > " + peer + " ; exit 0 ;;\n" +
		"  show-options*" + peerLeftOption + "*) /bin/cat " + peer + " 2>/dev/null ; exit 0 ;;\n" +
		"esac\ncase \"$1\" in\n" +
		"  has-session) exit 0 ;;\n" +
		"  list-panes) printf '1 %%3\\n' ;;\n" +
		"  set-option) [ -e " + left + ".broken ] && exit 1\n" +
		"    case \"$3\" in\n" +
		"    -u) /bin/rm -f " + left + " ;;\n" +
		"    -o) [ -e " + left + " ] && echo already set && exit 1; echo \"$7\" > " + left + " ;;\n" +
		"    *) echo \"$6\" > " + left + " ;;\n" +
		"    esac ;;\n" +
		"  show-options) [ -e " + left + ".broken ] && exit 1 ; /bin/cat " + left + " 2>/dev/null || : ;;\n" +
		"  capture-pane) /bin/cat " + screen + " 2>/dev/null ;;\n" +
		"  load-buffer) /bin/cat >> " + keys + " ; echo >> " + keys + " ;;\n" +
		"  paste-buffer|send-keys) echo \"$@\" >> " + keys + " ;;\n" +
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

// recordRejection writes what claude 2.1.351 puts in its transcript for an Escape on a plan
// dialog.
func recordRejection(t *testing.T, sid, call string, at time.Time) {
	t.Helper()
	dir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := at.UTC().Format("2006-01-02T15:04:05.000Z")
	lines := `{"type":"assistant","timestamp":"` + ts + `","message":{"role":"assistant","content":[{"type":"tool_use","id":"` + call + `","name":"ExitPlanMode","input":{}}]}}` + "\n" +
		`{"type":"user","timestamp":"` + ts + `","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"` + call + `","is_error":true,"content":"The user doesn't want to proceed with this tool use. The tool use was rejected"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
}

// ageDialog moves what the hooks have stored for sid ten seconds into the past, so that a
// decision can be recorded after it and still be older than planDialogSettle.
func ageDialog(t *testing.T, sid string) {
	t.Helper()
	then := time.Now().Add(-10 * time.Second)
	files, _ := filepath.Glob(filepath.Join(paths.AgentStateDir(), "*", sid+".*"))
	if len(files) == 0 {
		t.Fatal("nothing stored to age")
	}
	for _, f := range files {
		if err := os.Chtimes(f, then, then); err != nil {
			t.Fatal(err)
		}
	}
}

// decidedAt is a decision recorded after what ageDialog aged, long enough ago to be believed.
func decidedAt() time.Time { return time.Now().Add(-5 * time.Second) }

func footerFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "tmuxx", "testdata", "footers", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The chat reply that follows a rejected plan reaches the session with no Console open and before
// any pane self-heal, whether or not the dialog's own permission prompt was recorded.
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
		ageDialog(t, sid)
		recordRejection(t, sid, "toolu_1", time.Now().Add(-5*time.Second))

		// The check reads: it retires nothing, so a hook writing meanwhile loses nothing.
		if got := promptBlocker(m.Name); got != "" {
			t.Fatalf("prompted=%v: promptBlocker = %q, want free", prompted, got)
		}
		if _, ok := status.ReadPendingPlan(sid); !ok {
			t.Errorf("prompted=%v: the check removed the pending plan", prompted)
		}

		before := len(keys())
		if err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember}); err != nil {
			t.Fatalf("prompted=%v: reply refused: %v", prompted, err)
		}
		got := keys()[before:]
		// Text and Enter, both into the pane the check read.
		if len(got) != 2 || got[0] != "send-keys -t %3 -l -- use tabs instead" || got[1] != "send-keys -t %3 Enter" {
			t.Fatalf("prompted=%v: reply not typed and submitted: %q", prompted, got)
		}
	}
}

// A carried answer is typed after its request has returned, with no second look, so a dismissed
// plan keeps it refused and its card stays.
func TestCarriedAnswerWaitsForTheStoredStateToHeal(t *testing.T) {
	m, sid := planFileEnv(t, "")
	keys, show := dialogPane(t)
	// Should the refusal regress, the handler must not start the real delivery, which would
	// outlive the test's HOME and PATH.
	prev := deliverInitialPromptFn
	deliverInitialPromptFn = func(string, string, initialRaise) {}
	t.Cleanup(func() { deliverInitialPromptFn = prev })
	raisePlan(t, sid, "# Plan", "toolu_1")
	show(composerFrame)
	ageDialog(t, sid)
	recordRejection(t, sid, "toolu_1", decidedAt())
	if !status.PutCarried(sid, status.Carried{Kind: "permission", Permission: "Bash · ls"}, "halt") {
		t.Fatal("the carried interaction cannot be written")
	}
	if got := promptBlocker(m.Name); got != "" {
		t.Fatalf("promptBlocker = %q, want the premise: a send that looks again is free", got)
	}

	w := callHandler(HandleSessionCarriedAnswer, http.MethodPost, m.Name, `{"decision":"continue"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "plan_pending") {
		t.Fatalf("carried answer = %d %s, want 409 plan_pending", w.Code, w.Body)
	}
	if _, ok := status.ReadCarried(sid); !ok {
		t.Fatal("the card was dropped")
	}
	if got := keys(); len(got) != 0 {
		t.Fatalf("typed: %q", got)
	}
}

// Anything short of this plan's own result with the main composer on screen keeps the reply out:
// a typed Enter would answer whatever dialog is open.
func TestDismissedPlanDialogNeedsEveryProof(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, sid string, show func(string))
	}{
		// The state is written before claude draws the dialog, so the composer can still show.
		{"the result is an earlier plan's", func(t *testing.T, sid string, show func(string)) {
			recordRejection(t, sid, "toolu_0", decidedAt())
			show(composerFrame)
		}},
		// A dialog queued behind the plan's may not be drawn yet.
		{"the result was only just recorded", func(t *testing.T, sid string, show func(string)) {
			recordRejection(t, sid, "toolu_1", time.Now())
			show(composerFrame)
		}},
		{"the plan's dialog is on screen", func(t *testing.T, sid string, show func(string)) {
			recordRejection(t, sid, "toolu_1", decidedAt())
			show(footerFixture(t, "modal_plan_approval.txt"))
		}},
		// A prompt queued behind the plan's dialog is older than the decision that revealed it.
		{"a queued permission prompt is on screen", func(t *testing.T, sid string, show func(string)) {
			status.WritePendingPermission(sid, "Bash")
			ageDialog(t, sid)
			recordRejection(t, sid, "toolu_1", decidedAt())
			show("────────\n Bash command\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel")
		}},
		{"a permission prompt raised after the decision", func(t *testing.T, sid string, show func(string)) {
			recordRejection(t, sid, "toolu_1", decidedAt())
			status.WritePendingPermission(sid, "Bash")
			show(composerFrame)
		}},
		{"a modal state written after the decision", func(t *testing.T, sid string, show func(string)) {
			recordRejection(t, sid, "toolu_1", decidedAt())
			status.Persist(sid, "permission")
			show(composerFrame)
		}},
		{"the input box is bound to a background agent", func(t *testing.T, sid string, show func(string)) {
			recordRejection(t, sid, "toolu_1", decidedAt())
			show(footerFixture(t, "agents_rail_agent_selected.txt"))
		}},
		{"the pane is unreadable", func(t *testing.T, sid string, show func(string)) {
			recordRejection(t, sid, "toolu_1", decidedAt())
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			keys, show := dialogPane(t)
			raisePlan(t, sid, "# Plan", "toolu_1")
			ageDialog(t, sid)
			c.setup(t, sid, show)

			err := injectSessionPrompt(m.Name, "use tabs instead", agents.Origin{Kind: agents.OriginMember})
			if !errors.Is(err, errInjectDecisionPending) {
				t.Fatalf("inject = %v, want errInjectDecisionPending", err)
			}
			if got := keys(); len(got) != 0 {
				t.Fatalf("typed into an open dialog: %q", got)
			}
		})
	}
}
