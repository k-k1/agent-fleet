package sessionx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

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

// A create's initial prompt looks again before its Enter too. The text may sit behind the
// dialog, so the create settles failed with the reason the Console words as "left in the box",
// never as a plain refusal that invites a second copy.
func TestInitialPromptSkipsTheEnterForADialogOpenedWhileTyping(t *testing.T) {
	f := newEnterLookFake(t)
	const name = "initial_dialog"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude,
		InitialPromptState: session.InitialPromptPending})
	rule := strings.Repeat("─", 40)
	f.setFrame(rule + "\n❯ \n" + rule + "\n  ⏸ manual mode on · ← for agents\n")
	f.openDialog.Store(true)
	enterBlocker = func(string, string) string {
		if f.dialog.Load() {
			return "permission"
		}
		return ""
	}
	deliverInitialPrompt(name, "first task")
	m, _ := session.ReadMeta(name)
	if m.InitialPromptState != session.InitialPromptFailed || m.InitialPromptReason != "prompt_left_in_box" {
		t.Fatalf("state/reason = %q/%q, want failed/prompt_left_in_box; tmux %q", m.InitialPromptState, m.InitialPromptReason, f.logged())
	}
	if !f.typed() {
		t.Fatalf("the prompt was not typed: %q", f.logged())
	}
	if f.entered() {
		t.Fatalf("an Enter went to the dialog: %q", f.logged())
	}
}
