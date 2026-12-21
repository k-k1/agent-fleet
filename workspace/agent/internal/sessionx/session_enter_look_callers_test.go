package sessionx

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func TestInputConfirmResendChecksForDialog(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dialog     bool
		wantEnters int
		wantStatus int
		wantCode   string
	}{
		{"dialog", true, 1, http.StatusConflict, "prompt_left_in_box"},
		{"free", false, 2, http.StatusBadGateway, "delivery_unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newEnterLookFake(t)
			t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
			const prompt = "a draft awaiting submit"
			m := session.Meta{Name: "resend_" + tc.name, Dir: t.TempDir(), Kind: session.KindClaude}
			session.WriteMeta(m)
			rule := strings.Repeat("─", 40)
			f.setFrame(rule + "\n❯ \n" + rule + "\n")
			typings := 0
			f.onPause = func() {
				typings++
				f.setFrame(rule + "\n❯ " + prompt + "\n" + rule + "\n")
			}
			enterBlocker = func(string, string) string {
				if tc.dialog && f.entered() {
					return "permission"
				}
				return ""
			}
			// The first Enter leaves the draft in place. Neither Enter creates a turn
			// in this fake, so the free control still reports delivery_unconfirmed.
			prevConfirm, prevRetry := deliveryConfirmWindow, deliveryRetryWindow
			deliveryConfirmWindow, deliveryRetryWindow = 0, 0
			t.Cleanup(func() { deliveryConfirmWindow, deliveryRetryWindow = prevConfirm, prevRetry })

			rec := postInput(t, m.Name, `{"prompt":"`+prompt+`","confirm":true}`)
			keys := f.logged()
			if n := strings.Count(keys, "send-keys -t %7 Enter\n"); typings != 1 || n != tc.wantEnters {
				t.Errorf("typed %d time(s), Enter sent %d time(s), want 1 and %d; tmux %q", typings, n, tc.wantEnters, keys)
			}
			if rec.Code != tc.wantStatus || !strings.Contains(rec.Body.String(), `"code":"`+tc.wantCode+`"`) {
				t.Errorf("status = %d, body = %s, want %d %s", rec.Code, rec.Body.String(), tc.wantStatus, tc.wantCode)
			}
		})
	}
}

// The delivery retry retypes a prompt that vanished without a turn. A dialog may be what took
// it, so the retype looks again before its Enter, as a send does: a dialog opened during the
// wait gets no Enter, and the refusal is the retry's error, not a delivered turn.
func TestDeliveryRetypeSkipsTheEnterForADialogOpenedWhileTyping(t *testing.T) {
	for _, dialog := range []bool{true, false} {
		name := map[bool]string{true: "retype_dialog", false: "retype_free"}[dialog]
		t.Run(name, func(t *testing.T) {
			f := newEnterLookFake(t)
			cfg := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", cfg)
			m := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude}
			session.WriteMeta(m)
			proj := filepath.Join(cfg, "projects", "-retype")
			if err := os.MkdirAll(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(proj, session.UUID(m.Dir, m.Name)+".jsonl")
			if err := os.WriteFile(log, []byte(`{"type":"assistant","message":{"content":[]}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			// An empty composer: the prompt vanished, so it is typed again.
			rule := strings.Repeat("─", 40)
			f.setFrame(rule + "\n❯ \n" + rule + "\n  ⏸ manual mode on · ← for agents\n")
			f.openDialog.Store(dialog)
			enterBlocker = func(string, string) string {
				if f.dialog.Load() {
					return "permission"
				}
				return ""
			}
			prevConfirm, prevRetry := deliveryConfirmWindow, deliveryRetryWindow
			deliveryConfirmWindow, deliveryRetryWindow = 100*time.Millisecond, 100*time.Millisecond
			t.Cleanup(func() { deliveryConfirmWindow, deliveryRetryWindow = prevConfirm, prevRetry })

			_, err := confirmPromptDelivery(m, "%7", "a vanished prompt", deliveryBaseline(m), "")
			if !f.typed() {
				t.Fatalf("the prompt was not retyped: err %v, tmux %q", err, f.logged())
			}
			if dialog {
				if err == nil || !strings.Contains(err.Error(), "prompt_left_in_box") {
					t.Fatalf("err = %v, want the retry refused with prompt_left_in_box", err)
				}
				if f.entered() {
					t.Fatalf("an Enter went to the dialog: %q", f.logged())
				}
				return
			}
			if !f.entered() {
				t.Fatalf("a free composer got no Enter: %q", f.logged())
			}
		})
	}
}

// userLineAfterRetype makes the retype the one that lands: no turn shows after the first typing,
// and a user line with the prompt is appended to the conversation log inside the wait before the
// retype's Enter. It returns how many times the keys went in.
func userLineAfterRetype(t *testing.T, m session.Meta, prompt string) (typings func() int) {
	t.Helper()
	n := 0
	prev := submitPause
	t.Cleanup(func() { submitPause = prev })
	submitPause = func(d time.Duration) {
		n++
		if n == 2 {
			logs, _ := filepath.Glob(filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "*", session.UUID(m.Dir, m.Name)+".jsonl"))
			if len(logs) != 1 {
				t.Fatalf("conversation logs = %v, want one", logs)
			}
			f, err := os.OpenFile(logs[0], os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			line := `{"type":"user","message":{"role":"user","content":"` + prompt + `"}}` + "\n"
			if _, err := f.WriteString(line); err != nil {
				t.Fatal(err)
			}
		}
		prev(d)
	}
	return func() int { return n }
}

func enterCount(keys []string) int {
	n := 0
	for _, k := range keys {
		if k == "send-keys -t %3 Enter" {
			n++
		}
	}
	return n
}

// The decided plan can still be in the status store when the reply's first Enter is lost.
// The retry needs the plan id that let the original send look past that state.
func TestInputConfirmResendKeepsThePlanItsSendPassed(t *testing.T) {
	m, _, keys, show := rejectedPlanReply(t, false)
	const prompt = "use tabs instead"
	prevBlocker, prevPause := enterBlocker, submitPause
	prevConfirm, prevRetry := deliveryConfirmWindow, deliveryRetryWindow
	t.Cleanup(func() {
		enterBlocker, submitPause = prevBlocker, prevPause
		deliveryConfirmWindow, deliveryRetryWindow = prevConfirm, prevRetry
	})
	enterBlocker = storedDialog
	deliveryConfirmWindow, deliveryRetryWindow = 0, 0
	typings := 0
	submitPause = func(d time.Duration) {
		typings++
		show(strings.Replace(composerFrame, "❯ ", "❯ "+prompt, 1))
		prevPause(d)
	}

	before := len(keys())
	rec := postInput(t, m.Name, `{"prompt":"`+prompt+`","confirm":true}`)
	got := keys()[before:]
	if typings != 1 || enterCount(got) != 2 || rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"delivery_unconfirmed"`) {
		t.Fatalf("reply = %d %s, typings %d, keys %q; want delivery_unconfirmed after typing once and resending Enter", rec.Code, rec.Body.String(), typings, got)
	}
}

// A reply typed right after a rejected plan passes the look with that plan (its stored state is
// still there as a pending plan), and when the prompt then vanishes, the retype looks again with the same plan: a
// retype that lost it would be refused by the state the decided plan left behind, and the send
// answered delivery_unconfirmed where main heals it. The retype is /input's own confirm path.
func TestInputConfirmRetypeKeepsThePlanItsSendPassed(t *testing.T) {
	m, _, keys, _ := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	typings := userLineAfterRetype(t, m, "use tabs instead")
	prevConfirm, prevRetry := deliveryConfirmWindow, deliveryRetryWindow
	deliveryConfirmWindow, deliveryRetryWindow = 150*time.Millisecond, 3*time.Second
	t.Cleanup(func() { deliveryConfirmWindow, deliveryRetryWindow = prevConfirm, prevRetry })
	rec := postInput(t, m.Name, `{"prompt":"use tabs instead","confirm":true}`)
	got := keys()
	if rec.Code != http.StatusOK || typings() != 2 || enterCount(got) != 2 {
		t.Fatalf("reply = %d %s, typings %d, keys %q; want 200, typed twice, an Enter each", rec.Code, rec.Body.String(), typings(), got)
	}
}

// The same retype with a plan that was not decided is a dialog: no Enter, whether the plan id it
// is given is the pending one (the send passed it because it was pending then) or another.
func TestConfirmRetypeRefusesAPlanNoDecisionExplains(t *testing.T) {
	for _, c := range []struct {
		name string
		id   func(sid string) string
	}{
		{"the same plan", func(sid string) string { return status.PendingPlanID(sid) }},
		{"another plan", func(sid string) string { return status.PendingPlanID(sid) + "-other" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, sid := planFileEnv(t, "")
			keys, show := dialogPane(t)
			raisePlan(t, sid, "# Plan", "toolu_1")
			show(composerFrame)
			ageDialog(t, sid)
			enterBlocker = storedDialog
			prevConfirm, prevRetry := deliveryConfirmWindow, deliveryRetryWindow
			deliveryConfirmWindow, deliveryRetryWindow = 100*time.Millisecond, 100*time.Millisecond
			t.Cleanup(func() { deliveryConfirmWindow, deliveryRetryWindow = prevConfirm, prevRetry })
			logDir := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "p")
			if err := os.MkdirAll(logDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(logDir, sid+".jsonl"), []byte(`{"type":"assistant","message":{"content":[]}}`+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			typings := 0
			prev := submitPause
			t.Cleanup(func() { submitPause = prev })
			submitPause = func(d time.Duration) { typings++; prev(d) }

			_, err := confirmPromptDelivery(m, "%3", "a vanished prompt", deliveryBaseline(m), c.id(sid))
			if err == nil || !strings.Contains(err.Error(), "prompt_left_in_box") {
				t.Fatalf("err = %v, want the retype refused with prompt_left_in_box", err)
			}
			if typings != 1 {
				t.Fatalf("the retype ran %d time(s), want once (typed, then refused before its Enter)", typings)
			}
			if n := enterCount(keys()); n != 0 {
				t.Fatalf("%d Enter(s) went to a pending plan dialog: %q", n, keys())
			}
		})
	}
}

// The launch prompt's own confirm retypes with the plan pending when its keys went in, for the
// same reason: it can be a /input when_ready to a running session whose plan was just rejected.
func TestInitialPromptRetypeKeepsThePlanPendingWhenItWasTyped(t *testing.T) {
	m, _, keys, _ := rejectedPlanReply(t, false)
	enterBlocker = storedDialog
	typings := userLineAfterRetype(t, m, "use tabs instead")
	prevConfirm, prevRetry := deliveryConfirmWindow, deliveryRetryWindow
	deliveryConfirmWindow, deliveryRetryWindow = 150*time.Millisecond, 3*time.Second
	t.Cleanup(func() { deliveryConfirmWindow, deliveryRetryWindow = prevConfirm, prevRetry })

	if got := typeInitialPrompt(m.Name, "use tabs instead"); got != session.InitialPromptDelivered {
		t.Fatalf("typeInitialPrompt = %q, typings %d, keys %q; want delivered", got, typings(), keys())
	}
	if n := enterCount(keys()); n < 2 {
		t.Fatalf("%d Enter(s), keys %q; want one for the typing and one for the retype", n, keys())
	}
}
