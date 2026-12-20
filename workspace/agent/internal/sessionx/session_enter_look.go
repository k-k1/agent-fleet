package sessionx

import (
	"context"
	"log"
	"net/http"
	"time"
)

var (
	// enterLookTimeout bounds dialogBeforeEnter. It runs under the terminal lock, after the text
	// went in, so it is kept well inside finalLookTimeout.
	enterLookTimeout = time.Second
	// enterBlocker is promptBlocker for dialogBeforeEnter, apart from sendBlocker, which counts a
	// boot wait's reads. Tests replace both.
	enterBlocker = promptBlocker
)

// dialogBeforeEnter is the look right before a free-text send's Enter, after its text went in.
// The send's guard read the pending dialog before the text, and a dialog the CLI opened since
// (a background subagent's permission prompt) would take the Enter as its answer and confirm
// its highlighted row: a silent allow, approval or wrong answer. It reads what the guard reads,
// the stored state (promptBlocker), then, for a kind whose modal lives only on the pane
// (agents.SendBootProbe), the pane the Enter goes to.
//
// A read that does not answer in time, or a pane that cannot be read, is no evidence of a dialog
// and lets the Enter go: the text is already in the composer, and refusing on doubt would leave
// every send behind a slow read there instead of submitting it.
func dialogBeforeEnter(name, pane string) error {
	ctx, cancel := context.WithTimeout(context.Background(), enterLookTimeout)
	defer cancel()
	read := enterBlocker
	ch := make(chan string, 1)
	go func() { ch <- read(name) }()
	select {
	case st := <-ch:
		if st != "" {
			return enterBehindDialog(name, st)
		}
	case <-ctx.Done():
		// Left to finish on its own limits, as bootWatch.blocker leaves it.
	}
	b := &bootWatch{name: name, pane: pane, kind: promptKind(name)}
	if p, probes := bootProbe(b.kind); probes {
		if s, ok := b.screen(ctx); ok {
			if st := p.ScreenModal(s); st != "" {
				return enterBehindDialog(name, st)
			}
		}
	}
	return nil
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
