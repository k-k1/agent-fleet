package sessionx

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

var (
	// enterLookTimeout bounds each read of dialogBeforeEnter: the stored state, then the pane. It
	// runs under the terminal lock, after the text went in.
	enterLookTimeout = time.Second
	// enterBlocker is storedDialog for dialogBeforeEnter, apart from sendBlocker, which counts a
	// boot wait's reads. Tests replace both.
	enterBlocker = storedDialog
	// enterStoredState is storedDialog's read of the stored state. A test seam: a sweep can finish
	// right after it.
	enterStoredState = storedPromptBlocker
	// guardBlocker is promptBlocker for the dialog check of a send that looks again before its
	// Enter, right before its text. A test seam: a sweep can run right after it.
	guardBlocker = promptBlocker
)

// dialogBeforeEnter is the look right before a free-text send's Enter, after its text went in. The
// delivery retry makes it too.
// The send's guard read the pending dialog before the text, and a dialog the CLI opened since
// (a background subagent's permission prompt) would take the Enter as its answer and confirm
// its highlighted row: a silent allow, approval or wrong answer. It reads the stored state
// (storedDialog), then checks the pane the Enter targets for dialogs known only from the screen.
//
// A read that does not answer in time, or a pane that cannot be read, is no evidence of a dialog
// and lets the Enter go: the text is already in the composer, and refusing on doubt would leave
// every send behind a slow read there instead of submitting it.
//
// plan is the plan presentation pending when the send's guard looked (pendingPlanOf), so that the
// stored state that plan leaves behind is not taken for a new dialog.
func dialogBeforeEnter(name, pane, plan string) error {
	kind := promptKind(name)
	read := enterBlocker
	ch := make(chan string, 1)
	go func() { ch <- read(name, plan) }()
	select {
	case st := <-ch:
		if st != "" {
			return enterBehindDialog(name, st)
		}
	case <-time.After(enterLookTimeout):
		// Left to finish on its own limits, as bootWatch.blocker leaves it.
	}
	if kind == session.KindClaude {
		if claudeConnectorSignInOnPane(pane) {
			return enterBehindDialog(name, claude.ConnectorSignInState)
		}
		return nil
	}
	p, probes := bootProbe(kind)
	if !probes {
		return nil
	}
	// Its own budget: a slow stored state must not cost the pane read, which is local.
	ctx, cancel := context.WithTimeout(context.Background(), enterLookTimeout)
	defer cancel()
	b := &bootWatch{name: name, pane: pane, kind: kind}
	if s, ok := b.screen(ctx); ok {
		if st := p.ScreenModal(s); st != "" {
			return enterBehindDialog(name, st)
		}
	}
	return nil
}

func claudeConnectorSignInOnPane(pane string) bool {
	if pane == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), enterLookTimeout)
	defer cancel()
	screen, err := captureBootPane(ctx, pane)
	return err == nil && claude.ConnectorSignIn(screen)
}

// storedDialog is promptBlocker for a kind whose dialogs reach the status store through its
// hooks, and "" for an agents.ModalProbe kind. A probe reads live sources that the typed text is
// now part of, or the session's active pane rather than the one the Enter goes to: kiro's reads a
// prompt naming "requires approval" as a question, and codex's a lock screen in another pane.
// Refusing on those would leave a send that is free in the box.
//
// The plan the guard looked past (plan, its presentation id) is judged by its decision alone
// (planDecidedFor), not by its screen and not by its payload. The guard read that screen before the
// text went in; read again now it is the session's active pane, which a pane switch or a failed
// capture turns into a refusal of a free send. And a /messages poll sweeps a decided plan in steps
// (the plan payload, the permission prompt it masked, then the state), so between them the same
// plan reads as a bare plan or permission state. A new plan presentation, or a permission prompt
// or modal state recorded after the decision, still refuses.
func storedDialog(name, plan string) string {
	meta, ok := session.ReadMeta(name)
	if !ok {
		return ""
	}
	if a, _ := RegisteredAgent(meta.Kind); a != nil {
		if _, live := a.(agents.ModalProbe); live {
			return ""
		}
	}
	blocked := enterStoredState(name)
	if (blocked == "plan" || blocked == "permission") && plan != "" {
		sid := session.UUID(meta.Dir, name)
		if now := status.PendingPlanID(sid); (now == "" || now == plan) && planDecidedFor(meta, plan) {
			return ""
		}
	}
	return blocked
}

// pendingPlanOf is the plan presentation id pending for name now, "" when none: what a send's
// guard looks past, for dialogBeforeEnter. A guard reads it as its look starts, since a sweep can
// take the record away before any read after the look.
func pendingPlanOf(name string) string {
	meta, ok := session.ReadMeta(name)
	if !ok {
		return ""
	}
	return status.PendingPlanID(session.UUID(meta.Dir, name))
}

// enterBehindDialog is the refusal of an Enter a dialog would take. The text was typed and may
// still be in the composer behind the dialog, so it answers prompt_left_in_box, never the dialog's
// own code: that one says nothing was sent, and a sender who sends again after answering the
// dialog would append a second copy to the first.
func enterBehindDialog(name, state string) *sendRefused {
	log.Printf("send to %s: a dialog (%s) opened while the prompt was typed; Enter not pressed", name, state)
	return &sendRefused{status: http.StatusConflict, code: "prompt_left_in_box",
		msg: "文面の入力中にダイアログ（" + state + "）が開いたため、送信していません。文面が端末の入力欄に残っている可能性があります。端末でダイアログに答えてから、送信するか消してください / " +
			"a dialog (" + state + ") opened while the prompt was being typed, so it was not submitted and may still be in the terminal's input box; " +
			"answer the dialog in the terminal, then submit or clear the text there"}
}
