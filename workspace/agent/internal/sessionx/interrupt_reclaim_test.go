package sessionx

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Panes captured from claude 2.1.316 in the issue #3290 probe, trimmed.
const (
	rule = "────────────────────────────────────────"
	// The turn runs; the stopped prompt is in the history above an empty box.
	paneWorking = "❯ SLOW 再レビュー\n✽ Zigzagging…\n" + rule + "\n❯ \n" + rule + "\n  ⏵⏵ auto mode on · esc to interrupt\n"
	// Esc before the first byte: the prompt is back in the box.
	paneRestored = rule + "\n❯ SLOW 再レビュー\n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	// One Esc on a non-empty box.
	paneClearArmed = "                    Esc again to clear\n" + rule + "\n❯ SLOW 再レビュー\n" + rule + "\n  ⏵⏵ auto mode on\n"
	paneEmpty      = rule + "\n❯ \n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	paneOwnDraft   = "✽ Zigzagging…\n" + rule + "\n❯ a draft typed in the terminal\n" + rule + "\n  ⏵⏵ auto mode on\n"
)

// stubReclaim makes the pane a function of how many Escapes were sent so far (read from the
// fake tmux log), the stopped prompt fixed, and the polls instant.
func stubReclaim(t *testing.T, logPath, prompt string, pane func(escapes int) string) {
	t.Helper()
	oldCap, oldPrompt, oldSleep := reclaimCapture, interruptedPrompt, reclaimSleep
	reclaimCapture = func(string) string {
		n := 0
		for _, k := range sendKeysLines(t, logPath) {
			if k == "Escape" {
				n++
			}
		}
		return pane(n)
	}
	interruptedPrompt = func(session.Meta) string { return prompt }
	reclaimSleep = func(time.Duration) {}
	t.Cleanup(func() { reclaimCapture, interruptedPrompt, reclaimSleep = oldCap, oldPrompt, oldSleep })
	t.Cleanup(clearStrandedPrompts)
}

func clearStrandedPrompts() {
	unprovenBoxes.Range(func(k, _ any) bool {
		unprovenBoxes.Delete(k)
		return true
	})
	strandedPrompts.Range(func(k, _ any) bool {
		strandedPrompts.Delete(k)
		return true
	})
}

func runClaudeInterrupt(t *testing.T, prompt string, pane func(int) string) (keys []string, restored string, has bool) {
	t.Helper()
	logPath := fakeTmux(t)
	stubInterruptState(t, "working")
	stubReclaim(t, logPath, prompt, pane)
	name := "turn_reclaim"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	rec := postTurn(t, name, `{"op":"interrupt"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	r, has := body["restored"].(string)
	return sendKeysLines(t, logPath), r, has
}

// The prompt claude put back is cleared with Esc, Esc and handed to the Console; without
// that, the next send is typed after it and both run as one prompt.
func TestInterruptReclaimsRestoredPrompt(t *testing.T) {
	keys, restored, _ := runClaudeInterrupt(t, "SLOW 再レビュー", func(esc int) string {
		switch esc {
		case 0:
			return paneWorking
		case 1:
			return paneRestored
		case 2:
			return paneClearArmed
		}
		return paneEmpty
	})
	if restored != "SLOW 再レビュー" {
		t.Fatalf("restored = %q", restored)
	}
	if strings.Join(keys, ",") != "Escape,Escape,Escape" {
		t.Fatalf("keys = %v, want the stop and the two clearing Escapes", keys)
	}
}

// A stop after the first streamed byte restores nothing: one Escape and no "restored".
func TestInterruptWithoutRestoreSendsOnlyTheStop(t *testing.T) {
	keys, _, has := runClaudeInterrupt(t, "SLOW 再レビュー", func(esc int) string {
		if esc == 0 {
			return paneWorking
		}
		return paneEmpty
	})
	if has || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
}

// Text that was in the box before the stop was typed by someone in the terminal: the box is
// left alone even when it shows the stopped prompt afterwards.
func TestInterruptLeavesADraftTypedBeforeTheStop(t *testing.T) {
	keys, _, has := runClaudeInterrupt(t, "SLOW 再レビュー", func(esc int) string {
		if esc == 0 {
			return paneOwnDraft
		}
		return paneRestored
	})
	if has || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
}

// Text in the box that is not the stopped prompt is not ours to clear.
func TestInterruptLeavesOtherTextInTheBox(t *testing.T) {
	keys, _, has := runClaudeInterrupt(t, "a different prompt entirely", func(esc int) string {
		if esc == 0 {
			return paneWorking
		}
		return paneRestored
	})
	if has || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
}

// Without claude's "Esc again to clear" the second Esc is not sent: on an empty box a double
// Esc opens the rewind menu. Nothing is reported as restored either.
func TestInterruptClearNeedsTheClearHint(t *testing.T) {
	keys, _, has := runClaudeInterrupt(t, "SLOW 再レビュー", func(esc int) string {
		switch esc {
		case 0:
			return paneWorking
		case 1:
			return paneRestored
		}
		return paneEmpty // the first clearing Esc emptied it, or the hint never came
	})
	if has || strings.Join(keys, ",") != "Escape,Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
}

// The clear is for the stopped prompt only. Each pane below is what follows the stop when
// the prompt did NOT come back as such; none may be cleared and none may get a second Esc
// (on an empty box, a double Esc opens claude's rewind menu).
func TestInterruptLeavesWhatIsNotExactlyThePrompt(t *testing.T) {
	cases := map[string]string{
		// Same first 12 characters: a partial match is not the prompt.
		"similar text":      rule + "\n❯ Please review project beta\n" + rule + "\n",
		"paste placeholder": rule + "\n❯ [Pasted text #2 +100 lines]\n" + rule + "\n",
		// No box on screen; the prompt shows only in the history.
		"history only": "❯ Please review project alpha\n✽ Zigzagging…\n",
	}
	for name, after := range cases {
		t.Run(name, func(t *testing.T) {
			keys, _, has := runClaudeInterrupt(t, "Please review project alpha", func(esc int) string {
				if esc == 0 {
					return paneWorking
				}
				return after
			})
			if has || strings.Join(keys, ",") != "Escape" {
				t.Fatalf("keys = %v, restored present = %v", keys, has)
			}
		})
	}
}

// The hint has to be the line right above the box: the same words in the history (a
// conversation about claude's keys, say) do not make a second Esc safe.
func TestInterruptClearHintMustSitAboveTheBox(t *testing.T) {
	hintInHistory := "the hint reads Esc again to clear\n✽ done\n\n" + rule + "\n❯ SLOW 再レビュー\n" + rule + "\n"
	keys, _, has := runClaudeInterrupt(t, "SLOW 再レビュー", func(esc int) string {
		switch esc {
		case 0:
			return paneWorking
		case 1:
			return paneRestored
		}
		return hintInHistory
	})
	if has || strings.Join(keys, ",") != "Escape,Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
}

// A stop pressed while an earlier one still watches the box is not absorbed: claude may
// already be running the queued prompt the first Esc released. It waits for the pane and
// goes out.
func TestInterruptDuringReclaimWaitsAndIsSent(t *testing.T) {
	logPath := fakeTmux(t)
	stubInterruptState(t, "working")
	stubReclaim(t, logPath, "SLOW 再レビュー", func(int) string { return paneEmpty })
	name := "turn_reclaim_second"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	held, ok := lockTerminal(name, stopLockWait) // the first stop, mid-reclaim
	if !ok {
		t.Fatal("lock")
	}
	// The terminal locks are global: a stop that answers early must not leave this one held.
	unlock := sync.OnceFunc(held)
	defer unlock()
	polls, early := 0, false
	reclaimSleep = func(time.Duration) {
		if polls++; polls == 3 {
			early = len(sendKeysLines(t, logPath)) != 0
			unlock()
		}
	}
	rec := postTurn(t, name, `{"op":"interrupt"}`)
	if early {
		t.Fatal("the stop key went out while the first stop still held the pane")
	}
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "coalesced") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := sendKeysLines(t, logPath); strings.Join(got, ",") != "Escape" {
		t.Fatalf("keys = %v", got)
	}
}

// A send never types while a stop holds the pane: past the wait it is refused, untyped.
func TestSendRefusedWhileAStopHoldsThePane(t *testing.T) {
	logPath := fakeTmux(t)
	old := reclaimSleep
	t.Cleanup(func() { reclaimSleep = old })
	reclaimSleep = func(time.Duration) {}
	name := "turn_send_blocked"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	unlock, ok := lockTerminal(name, stopLockWait)
	if !ok {
		t.Fatal("lock")
	}
	defer unlock()
	rec := postTurn(t, name, `{"op":"start","prompt":"ごめん、先に1詰めよう"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stop_in_progress") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := sendKeysLines(t, logPath); len(got) != 0 {
		t.Fatalf("typed while a stop held the pane: %v", got)
	}
}

// Once the stop lets go, the send goes through.
func TestSendWaitsForAStopToFinish(t *testing.T) {
	logPath := fakeTmux(t)
	old := reclaimSleep
	t.Cleanup(func() { reclaimSleep = old })
	name := "turn_send_waits"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	held, ok := lockTerminal(name, stopLockWait)
	if !ok {
		t.Fatal("lock")
	}
	unlock := sync.OnceFunc(held)
	defer unlock()
	polls := 0
	reclaimSleep = func(time.Duration) {
		if polls++; polls == 3 {
			unlock()
		}
	}
	rec := postTurn(t, name, `{"op":"start","prompt":"next"}`)
	if rec.Code != http.StatusOK || polls < 3 {
		t.Fatalf("status = %d after %d polls, body = %s", rec.Code, polls, rec.Body.String())
	}
	if got := sendKeysLines(t, logPath); len(got) == 0 {
		t.Fatal("nothing typed")
	}
}

// Absorbing a second click covers the stop keys only: by the time the box is watched, a new
// stop must no longer be taken for this one.
func TestInterruptStopsAbsorbingBeforeTheReclaim(t *testing.T) {
	logPath := fakeTmux(t)
	stubInterruptState(t, "working")
	stubReclaim(t, logPath, "", func(esc int) string {
		if esc == 0 {
			return paneWorking
		}
		return paneEmpty
	})
	name := "turn_reclaim_absorb"
	absorbing := true
	interruptedPrompt = func(session.Meta) string {
		_, absorbing = interruptsInFlight.Load(name)
		return ""
	}
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	if rec := postTurn(t, name, `{"op":"interrupt"}`); rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if absorbing {
		t.Fatal("a second stop would still be absorbed while the box is watched")
	}
}

// A box captured from claude 2.1.316 (120 columns, a two-line draft, "❯" followed by NBSP, a
// blank row before the bottom rule) after one Esc.
var paneCaptured = strings.Repeat(" ", 100) + "Esc again to clear\n" + strings.Repeat("─", 120) +
	"\n❯\u00a0SLOW 一行目\n  二行目\n\n" + strings.Repeat("─", 120) + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"

// The same after one Esc in a Fleet session (claude 2.1.316 started with --name, 80 columns):
// the title is drawn into the top rule.
var paneTitled = strings.Repeat(" ", 60) + "Esc again to clear\n" + titledRule +
	"\n❯ 1から20までの素数を全部挙げて理由も説明して\n" + strings.Repeat("─", 80) + "\n\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"

var titledRule = strings.Repeat("─", 25) + " [AF:solkwlt] Live check #3290 (stop restores prompt) ─"

// A Japanese title drawn into the top rule (captured from claude in a Fleet session, 80 columns,
// issue #3408): 59 runes over an 80-rune bottom rule.
var wideTitledRule = "──── [AF:s36kevd] af-sandbox / acrt 配備担当（他セッションの依頼で配備・確認） ─"

var paneWideTitledEmpty = "※ recap: 次の依頼を始める前の段階です。\n  (disable recaps in /config)\n\n" + wideTitledRule +
	"\n❯ \n" + strings.Repeat("─", 80) + "\n\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"

// An AskUserQuestion modal: no input box on screen, so a stop cannot prove the box empty.
var paneQuestionModal = "☐ sandbox 後始末\n\nsandbox をこの後どうする？\n\n❯ 1. 今すぐ pause する\n  2. 起動したまま待機する\n" +
	"  3. Type something.\n\nEnter to select · ↑/↓ to navigate · Esc to cancel\n"

func TestClaudeBox(t *testing.T) {
	draft, above, ok := claudeBox(paneCaptured)
	if !ok || squashSpace(draft) != "SLOW一行目二行目" || above != clearHint {
		t.Fatalf("draft = %q, above = %q, ok = %v", draft, above, ok)
	}
	draft, above, ok = claudeBox(paneTitled)
	if !ok || squashSpace(draft) != "1から20までの素数を全部挙げて理由も説明して" || above != clearHint {
		t.Fatalf("titled: draft = %q, above = %q, ok = %v", draft, above, ok)
	}
	if draft, _, ok = claudeBox(paneWideTitledEmpty); !ok || squashSpace(draft) != "" {
		t.Fatalf("wide title: draft = %q, ok = %v", draft, ok)
	}
	// A titled top rule is not measured against the bottom one: how wide tmux draws a title's
	// emoji or combining marks is not this reader's to guess.
	for _, title := range []string{"─── 日e\u0301 " + strings.Repeat("─", 72), "──── [AF:s36kevd] ❤️ 👩‍💻 review ─"} {
		if draft, _, ok = claudeBox(title + "\n❯ \n" + strings.Repeat("─", 80) + "\n"); !ok || squashSpace(draft) != "" {
			t.Fatalf("title %q: draft = %q, ok = %v", title, draft, ok)
		}
	}
	for name, pane := range map[string]string{
		// A row of the draft that starts at column 0 is not claude's layout.
		"unindented row": rule + "\n❯ a\nb\n" + rule + "\n",
		"no top rule":    "❯ a\n" + rule + "\n",
		"rules differ":   rule + "\n❯ a\n" + rule + "──\n",
		"no prompt mark": rule + "\n  a\n" + rule + "\n",
		// A title only ever sits in the top rule.
		"titled bottom": titledRule + "\n❯ a\n" + titledRule + "\n",
		"short bottom":  titledRule + "\n❯ a\n" + strings.Repeat("─", minBoxRule-1) + "\n",
		"short title":   "─ x ─\n❯ a\n" + rule + "\n",
	} {
		if _, _, ok := claudeBox(pane); ok {
			t.Errorf("%s: read as a box", name)
		}
	}
}

// Rules and "❯" a member typed into the box are text inside the frame, not the frame: a draft
// that holds the stopped prompt plus more is not the stopped prompt, and nothing is erased.
func TestInterruptLeavesADraftThatOnlyLooksLikeTheBox(t *testing.T) {
	cases := map[string]string{
		"typed rule":       "❯ SLOW 再レビュー\n  ────────────────────────\n  消してはいけない追記",
		"typed hint and ❯": "❯ an example of the keys\n  Esc again to clear\n  ❯ SLOW 再レビュー",
	}
	for name, box := range cases {
		t.Run(name, func(t *testing.T) {
			restored := rule + "\n" + box + "\n" + rule + "\n  ⏵⏵ auto mode on\n"
			keys, _, has := runClaudeInterrupt(t, "SLOW 再レビュー", func(esc int) string {
				switch esc {
				case 0:
					return paneWorking
				case 1:
					return restored
				}
				return clearHint + "\n" + restored
			})
			if has || strings.Join(keys, ",") != "Escape" {
				t.Fatalf("keys = %v, restored present = %v", keys, has)
			}
		})
	}
}

// A stopped prompt the stop could not take out (here a paste placeholder) stays in the box, and
// the next send is refused rather than typed after it; once the box is empty again it goes out.
func TestSendRefusedWhileAStoppedPromptIsLeftInTheBox(t *testing.T) {
	placeholder := rule + "\n❯ [Pasted text #1 +50 lines]\n" + rule + "\n"
	pane := placeholder
	keys, _, has := runClaudeInterrupt(t, "Please review project alpha", func(esc int) string {
		if esc == 0 {
			return paneWorking
		}
		return pane
	})
	if has || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
	rec := postTurn(t, "turn_reclaim", `{"op":"start","prompt":"next prompt"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "stopped_prompt_in_box") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := strings.Join(sendKeysLines(t, os.Getenv("TMUX_TEST_LOG")), ","); got != "Escape" {
		t.Fatalf("typed after the stranded prompt: %v", got)
	}
	pane = paneEmpty
	if rec := postTurn(t, "turn_reclaim", `{"op":"start","prompt":"next prompt"}`); rec.Code != http.StatusOK {
		t.Fatalf("after the box was cleared: status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// The state that allows Ctrl+C is read once the pane is ours: a turn that ended while the stop
// waited for a send leaves an idle CLI, which Ctrl+C can exit.
func TestInterruptRereadsTheStateAfterWaitingForTheLock(t *testing.T) {
	logPath := fakeTmux(t)
	name := "turn_ctrlc_wait"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindCursor})
	held, ok := lockTerminal(name, stopLockWait) // a send typing
	if !ok {
		t.Fatal("lock")
	}
	unlock := sync.OnceFunc(held)
	defer unlock()
	st := "working"
	old, oldSleep := interruptLiveState, reclaimSleep
	t.Cleanup(func() { interruptLiveState, reclaimSleep = old, oldSleep })
	interruptLiveState = func(string, session.Meta) string { return st }
	polls := 0
	reclaimSleep = func(time.Duration) {
		if polls++; polls == 3 {
			st = "idle" // the turn ended meanwhile
			unlock()
		}
	}
	rec := postTurn(t, name, `{"op":"interrupt"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not_working") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := sendKeysLines(t, logPath); len(got) != 0 {
		t.Fatalf("keys = %v", got)
	}
}

// A send that holds the pane past the stop's wait gets no stop key in the middle of its typing:
// the stop is refused instead.
func TestInterruptRefusedWhileASendHoldsThePane(t *testing.T) {
	logPath := fakeTmux(t)
	stubInterruptState(t, "working")
	stubReclaim(t, logPath, "SLOW 再レビュー", func(int) string { return paneEmpty })
	name := "turn_stop_blocked"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	unlock, _ := lockTerminal(name, stopLockWait)
	defer unlock()
	rec := postTurn(t, name, `{"op":"interrupt"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "terminal_busy") {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := sendKeysLines(t, logPath); len(got) != 0 {
		t.Fatalf("keys = %v", got)
	}
}

// A Fleet session's box has its title in the top rule; the reclaim works there too.
func TestInterruptReclaimsFromATitledBox(t *testing.T) {
	prompt := "1から20までの素数を全部挙げて理由も説明して"
	bottom := strings.Repeat("─", 80)
	box := func(draft string) string {
		return "◐ medium · /effort\n" + titledRule + "\n❯ " + draft + "\n" + bottom + "\n\n  ⏵⏵ bypass permissions on\n"
	}
	keys, restored, _ := runClaudeInterrupt(t, prompt, func(esc int) string {
		switch esc {
		case 0:
			return box("")
		case 1:
			return box(prompt)
		case 2:
			return paneTitled
		}
		return box("")
	})
	if restored != prompt || strings.Join(keys, ",") != "Escape,Escape,Escape" {
		t.Fatalf("restored = %q, keys = %v", restored, keys)
	}
}

// claude logs the stopped prompt some 200 ms after the Enter, so a stop right after a send
// first reads the previous prompt (or none) from the transcript; the reclaim keeps reading.
func TestInterruptReclaimsAPromptLoggedLate(t *testing.T) {
	logPath := fakeTmux(t)
	stubInterruptState(t, "working")
	stubReclaim(t, logPath, "", func(esc int) string {
		switch esc {
		case 0:
			return paneWorking
		case 1:
			return paneRestored
		case 2:
			return paneClearArmed
		}
		return paneEmpty
	})
	reads := 0
	interruptedPrompt = func(session.Meta) string {
		if reads++; reads < 3 {
			return []string{"", "the previous prompt"}[reads-1]
		}
		return "SLOW 再レビュー"
	}
	name := "turn_reclaim_late"
	session.WriteMeta(session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude})
	rec := postTurn(t, name, `{"op":"interrupt"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"restored":"SLOW 再レビュー"`) {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

// A paste placeholder is never erased, even one whose line count fits the stopped prompt: a
// member can paste into the terminal during the watch window. The send is refused instead.
func TestInterruptKeepsAPlaceholderThatFitsThePrompt(t *testing.T) {
	prompt := strings.Repeat("line\n", 50) + "end"
	keys, _, has := runClaudeInterrupt(t, prompt, func(esc int) string {
		if esc == 0 {
			return paneWorking
		}
		return rule + "\n❯ [Pasted text #1 +50 lines]\n" + rule + "\n"
	})
	if has || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
	if rec := postTurn(t, "turn_reclaim", `{"op":"start","prompt":"next"}`); rec.Code != http.StatusConflict {
		t.Fatalf("status = %d", rec.Code)
	}
}

// lateRun stops with the box empty throughout the watch window, then lets late(esc) draw the
// pane for the next send.
func lateRun(t *testing.T, prompt string, late func(esc int) string, between ...func()) (code int, body string, keys []string) {
	t.Helper()
	windowOver := false
	_, _, _ = runClaudeInterrupt(t, prompt, func(esc int) string {
		if !windowOver {
			if esc == 0 {
				return paneWorking
			}
			return paneEmpty
		}
		return late(esc)
	})
	windowOver = true
	for _, f := range between {
		f()
	}
	rec := postTurn(t, "turn_reclaim", `{"op":"start","prompt":"next prompt"}`)
	return rec.Code, rec.Body.String(), sendKeysLines(t, os.Getenv("TMUX_TEST_LOG"))
}

// A prompt that reappears after the watch window is cleared when the next send looks again
// (issue #3302, case 2); the send then goes on and is not typed after it.
func TestSendClearsAPromptThatReappearedAfterTheWindow(t *testing.T) {
	code, body, keys := lateRun(t, "SLOW 再レビュー", func(esc int) string {
		switch esc {
		case 1:
			return paneRestored
		case 2:
			return paneClearArmed
		}
		return paneEmpty
	})
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", code, body)
	}
	if got := strings.Join(keys[:3], ","); got != "Escape,Escape,Escape" {
		t.Fatalf("keys = %v, want the stop and the two clearing Escapes first", keys)
	}
}

// Late, a placeholder is not ours to erase: the send is refused instead.
func TestSendRefusedForALatePlaceholder(t *testing.T) {
	prompt := strings.Repeat("line\n", 50) + "end"
	code, body, keys := lateRun(t, prompt, func(int) string {
		return rule + "\n❯ [Pasted text #1 +50 lines]\n" + rule + "\n"
	})
	if code != http.StatusConflict || !strings.Contains(body, "stopped_prompt_in_box") {
		t.Fatalf("status = %d, body = %s", code, body)
	}
	if strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v", keys)
	}
}

// Text in the box after a stop that cannot be proven to be the stopped prompt refuses the send
// and is not erased; the refusal holds until the box reads empty.
func TestSendRefusedForOtherTextAfterTheWindow(t *testing.T) {
	for name, pane := range map[string]string{
		"member draft":     paneOwnDraft,
		"prompt plus more": rule + "\n❯ SLOW 再レビュー and then some\n" + rule + "\n",
		"unreadable":       "no box here\n",
	} {
		t.Run(name, func(t *testing.T) {
			code, body, keys := lateRun(t, "SLOW 再レビュー", func(int) string { return pane })
			if code != http.StatusConflict || !strings.Contains(body, "stopped_prompt_in_box") || strings.Join(keys, ",") != "Escape" {
				t.Fatalf("status = %d, body = %s, keys = %v", code, body, keys)
			}
		})
	}
}

// Past the erase TTL even the exact prompt is left alone and the send refused.
func TestSendRefusedForAnExpiredLateRestore(t *testing.T) {
	code, body, keys := lateRun(t, "SLOW 再レビュー", func(int) string { return paneRestored }, func() {
		v, _ := lateWatch.Load("turn_reclaim")
		e := v.(lateWatchEntry)
		e.at = e.at.Add(-lateEraseTTL - time.Second)
		lateWatch.Store("turn_reclaim", e)
	})
	if code != http.StatusConflict || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("status = %d, body = %s, keys = %v", code, body, keys)
	}
}

// An entry armed for another pane (restarted session) or superseded by a newer stop does not
// apply.
func TestLateWatchIsBoundToPaneAndStop(t *testing.T) {
	code, _, _ := lateRun(t, "SLOW 再レビュー", func(int) string { return paneRestored }, func() {
		v, _ := lateWatch.Load("turn_reclaim")
		e := v.(lateWatchEntry)
		e.pane = "other-pane"
		lateWatch.Store("turn_reclaim", e)
	})
	if code != http.StatusOK {
		t.Fatalf("stale pane: status = %d", code)
	}
	// A newer stop that takes the prompt out (or has an unmeasured box) drops the armed entry.
	lateWatch.Store("turn_reclaim", lateWatchEntry{pane: "x", at: time.Now()})
	runClaudeInterrupt(t, "p", func(int) string { return paneOwnDraft })
	if _, ok := lateWatch.Load("turn_reclaim"); ok {
		t.Fatal("a newer stop left the older armed entry in place")
	}
}

// Sweeping an old entry must keep the guard: the session's next send still sees a prompt that
// reappeared meanwhile and is refused.
func TestLateWatchSweepKeepsTheGuard(t *testing.T) {
	code, body, keys := lateRun(t, "SLOW 再レビュー", func(int) string { return paneRestored }, func() {
		v, _ := lateWatch.Load("turn_reclaim")
		e := v.(lateWatchEntry)
		e.at = e.at.Add(-lateWatchKeep - time.Minute)
		lateWatch.Store("turn_reclaim", e)
		armLateWatch("other_session", "p", "")
		t.Cleanup(func() { lateWatch.Delete("other_session") })
	})
	if code != http.StatusConflict || !strings.Contains(body, "stopped_prompt_in_box") || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("status = %d, body = %s, keys = %v", code, body, keys)
	}
}

// firstPromptRun stops a session whose transcript yields no prompt (the first prompt, issue
// #3345) after the Agent submitted submitted into pane "%7"; the box then shows the paneAt(esc).
func firstPromptRun(t *testing.T, submitted string, age time.Duration, pane func(int) string) string {
	t.Helper()
	logPath := fakeTmux(t)
	stubReclaim(t, logPath, "", pane)
	t.Cleanup(func() { submittedPrompts.Delete("first_prompt"); lateWatch.Delete("first_prompt") })
	if submitted != "" {
		rememberSubmitted("first_prompt", "%7", submitted)
		v, _ := submittedPrompts.Load("first_prompt")
		sp := v.(submittedPrompt)
		sp.at = sp.at.Add(-age)
		submittedPrompts.Store("first_prompt", sp)
	}
	m := session.Meta{Name: "first_prompt", Dir: t.TempDir(), Kind: session.KindClaude}
	// The stop key itself, which also creates the fake tmux log the pane stub counts from.
	if err := sendNamedKeys("%7", []string{"Escape"}); err != nil {
		t.Fatal(err)
	}
	return reclaimInterruptedPrompt(m, "%7", paneEmpty)
}

func restoredPaneSteps(esc int) string {
	switch esc {
	case 0, 1:
		return paneRestored
	case 2:
		return paneClearArmed
	}
	return paneEmpty
}

// With no transcript prompt, the Agent's own fresh submission is reclaimed.
func TestReclaimFirstPromptFromOwnSubmission(t *testing.T) {
	if got := firstPromptRun(t, "SLOW 再レビュー", time.Second, restoredPaneSteps); got != "SLOW 再レビュー" {
		t.Fatalf("restored = %q", got)
	}
}

// A submission that is too old, or that the box does not hold exactly, is never erased.
func TestReclaimFirstPromptRefusesStaleOrDifferent(t *testing.T) {
	if got := firstPromptRun(t, "SLOW 再レビュー", submittedTTL+time.Minute, restoredPaneSteps); got != "" {
		t.Fatalf("stale submission reclaimed: %q", got)
	}
	if got := firstPromptRun(t, "another prompt", time.Second, restoredPaneSteps); got != "" {
		t.Fatalf("different text reclaimed: %q", got)
	}
}

// A submission serves one stop only, and only its own pane.
func TestSubmittedPromptIsConsumedAndPaneBound(t *testing.T) {
	rememberSubmitted("s_consume", "%7", "x")
	t.Cleanup(func() { submittedPrompts.Delete("s_consume") })
	if takeSubmitted("s_consume", "%1") != "" {
		t.Fatal("taken for another pane")
	}
	rememberSubmitted("s_consume", "%7", "x")
	if takeSubmitted("s_consume", "%7") != "x" || takeSubmitted("s_consume", "%7") != "" {
		t.Fatal("must be taken exactly once")
	}
}

// The transcript's copy wins when the box matches it.
func TestMatchingPromptPrefersTheTranscript(t *testing.T) {
	if got := matchingPrompt(paneRestored, "SLOW 再レビュー", "SLOW  再レビュー"); got != "SLOW 再レビュー" {
		t.Fatalf("got %q", got)
	}
}

// The late re-check at the next send uses the same fallback (issue #3345).
func TestLateRestoreClearsOwnSubmission(t *testing.T) {
	logPath := fakeTmux(t)
	stubReclaim(t, logPath, "", func(esc int) string {
		switch esc {
		case 1:
			return paneRestored
		case 2:
			return paneClearArmed
		}
		return paneEmpty
	})
	if err := sendNamedKeys("%7", []string{"Escape"}); err != nil { // the stop; creates the log
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "late_first", Dir: t.TempDir(), Kind: session.KindClaude})
	t.Cleanup(func() { lateWatch.Delete("late_first") })
	armLateWatch("late_first", "%7", "SLOW 再レビュー")
	if lateRestoredBlocks("late_first", "%7", true) {
		t.Fatal("send refused; the own submission should have been cleared")
	}
	reclaimCapture = func(string) string { return paneRestored } // restored by stubReclaim's cleanup
	armLateWatch("late_first", "%7", "")
	if !lateRestoredBlocks("late_first", "%7", true) {
		t.Fatal("without a known prompt the send must stay refused")
	}
}

// Every Agent-side submission path ends in typeLineAndSubmit (initial_prompt, sends, delivery
// retries), and that is what must remember the text; a slash command must not replace it.
func TestTypeLineAndSubmitRemembersTheSubmission(t *testing.T) {
	fakeTmux(t)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	session.WriteMeta(session.Meta{Name: "remember_me", Dir: t.TempDir(), Kind: session.KindClaude})
	t.Cleanup(func() { submittedPrompts.Delete("remember_me") })
	if err := typeLineAndSubmit("remember_me", "%7", "the first task"); err != nil {
		t.Fatal(err)
	}
	if err := typeLineAndSubmit("remember_me", "%7", "/remote-control"); err != nil {
		t.Fatal(err)
	}
	if got := takeSubmitted("remember_me", "%7"); got != "the first task" {
		t.Fatalf("remembered %q, want the prompt, not the slash command", got)
	}
}

// A stop puts the prompt back into the box as it was typed, so the remembered submission is the
// typed (shaped) form: an LRM the Agent removed before typing, or an image path it quoted, would
// otherwise keep restoredDraft from matching a first prompt claude had not logged yet (#3375).
func TestTypeLineAndSubmitRemembersTheTypedForm(t *testing.T) {
	fakeTmux(t)
	t.Setenv("AGENT_INPUT_SUBMIT_DELAY_MS", "0")
	session.WriteMeta(session.Meta{Name: "remember_shaped", Dir: t.TempDir(), Kind: session.KindClaude})
	t.Cleanup(func() { submittedPrompts.Delete("remember_shaped") })
	const p = "/home/dev/.cache/agent-fleet/pasted/sid/paste-1.png"
	sent := "the first\u200e task Open the following file(s) with the Read tool: " + p
	if err := typeLineAndSubmit("remember_shaped", "%7", sent); err != nil {
		t.Fatal(err)
	}
	want := "the first task Open the following file(s) with the Read tool: `" + p + "`"
	got := takeSubmitted("remember_shaped", "%7")
	if got != want {
		t.Fatalf("remembered %+q, want the typed form %+q", got, want)
	}
	if !restoredDraft(rule+"\n❯ "+want+"\n"+rule+"\n  ⏵⏵ auto mode on\n", got) {
		t.Fatal("the restored draft does not match the remembered submission")
	}
}

// claude restores the prompt it submitted, without the invisible characters it strips (a
// zero-width space), and that is the text its transcript logs; the remembered submission still
// has them. The box is compared strictly, so it is taken for the transcript's copy, never for an
// edited one, and with no transcript copy yet it is left (and the next send refused) rather than
// erased on a guess (#3375).
func TestRestoredBoxIsMatchedByClaudesOwnCopy(t *testing.T) {
	box := func(s string) string { return rule + "\n❯ " + s + "\n" + rule + "\n  ⏵⏵ auto mode on\n" }
	own := "a\u200bb c"
	if got := matchingPrompt(box("ab c"), "ab c", own); got != "ab c" {
		t.Fatalf("matched %+q, want the transcript's copy", got)
	}
	if got := matchingPrompt(box("ab c"), "", own); got != "" {
		t.Fatalf("matched %+q with no transcript copy, want none", got)
	}
	// A member's edit of the restored box (a joiner added or removed) is not the prompt.
	for _, edited := range []string{"👩💻", "❤"} {
		for _, logged := range []string{"👩\u200d💻", "❤\ufe0f"} {
			if got := matchingPrompt(box(edited), logged, logged); got != "" {
				t.Errorf("box %+q matched %+q", edited, got)
			}
		}
	}
}

// The submission is remembered before the Enter goes out, so a stop that runs right after the
// Enter without the terminal lock always finds it; a failed Enter takes it back.
func TestSubmissionIsRememberedBeforeTheEnter(t *testing.T) {
	logPath := fakeTmux(t)
	bin := filepath.Dir(logPath)
	gate := filepath.Join(bin, "go")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$TMUX_TEST_LOG"
case "$1" in
  list-panes) printf '1 %%7\n' ;;
  send-keys) case "$*" in *Enter) while [ ! -e "` + gate + `" ]; do sleep 0.01; done; [ -e "` + gate + `.fail" ] && exit 1 ;; esac ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	session.WriteMeta(session.Meta{Name: "before_enter", Dir: t.TempDir(), Kind: session.KindClaude})
	t.Cleanup(func() { submittedPrompts.Delete("before_enter") })
	done := make(chan error, 1)
	go func() { done <- typeLineAndSubmit("before_enter", "%7", "first task") }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, ok := submittedPrompts.Load("before_enter"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not remembered while the Enter was still pending")
		}
		time.Sleep(5 * time.Millisecond)
	}
	os.WriteFile(gate+".fail", nil, 0o644)
	os.WriteFile(gate, nil, 0o644)
	if err := <-done; err == nil {
		t.Fatal("expected the failing Enter to be reported")
	}
	if got := takeSubmitted("before_enter", "%7"); got != "" {
		t.Fatalf("a prompt whose Enter failed stayed remembered: %q", got)
	}
}

// A failed Enter takes back only its own entry: an equal-text entry a later send stored stays.
func TestForgetSubmittedKeepsALaterEqualEntry(t *testing.T) {
	t.Cleanup(func() { submittedPrompts.Delete("forget_own") })
	a := rememberSubmitted("forget_own", "%7", "X")
	time.Sleep(2 * time.Millisecond)
	rememberSubmitted("forget_own", "%7", "X")
	forgetSubmitted("forget_own", a)
	if got := takeSubmitted("forget_own", "%7"); got != "X" {
		t.Fatalf("the later send's entry was removed: %q", got)
	}
	b := rememberSubmitted("forget_own", "%7", "X")
	forgetSubmitted("forget_own", b)
	if got := takeSubmitted("forget_own", "%7"); got != "" {
		t.Fatalf("own entry stayed: %q", got)
	}
}

// The stop of issue #3373 came during a UserPromptSubmit hook, with a tip and a recap block
// around the box. The capture is rebuilt from the issue's description, not recorded: the
// terminal recording attached to the issue is a diff stream that does not contain the box frame,
// so whether claudeBox reads this exact pane could not be shown from it. What the tests below
// pin is that whatever the pre-stop read, the next send is not glued to a restored prompt.
const (
	paneHookRunning = "※ recap: PR #3361 の許可カードの修正を、この環境で確かめる\n\n" +
		"✻ Transmuting… (running UserPromptSubmit hook · 0s)\n  ⎿ Tip: Use /agents to launch specialized subagents\n\n" +
		rule + "\n❯ \n" + rule + "\n  ⏵⏵ auto mode on\n"
	// The same moment on a frame claudeBox cannot read (no bottom rule on screen).
	paneHookUnreadable = "※ recap: PR #3361\n✻ Transmuting… (running UserPromptSubmit hook · 0s)\n  ⎿ Tip: x\n\n" +
		rule + "\n❯ \n  ⏵⏵ auto mode on\n"
	paneUnreadableRestored = "✻ Transmuting…\n\n" + rule + "\n❯ echo live-check-3361 を実行して\n  ⏵⏵ auto mode on\n"
)

func TestClaudeBoxReadsAHookRunningPane(t *testing.T) {
	if !composerEmpty(paneHookRunning) {
		t.Fatal("a hook-running pane with an empty box must read as empty")
	}
	if composerEmpty(paneHookUnreadable) {
		t.Fatal("a pane without a readable frame must not read as empty")
	}
}

func unprovenSend(t *testing.T) int {
	return postTurn(t, "turn_reclaim", `{"op":"start","prompt":"next prompt"}`).Code
}

// A stop whose pre-stop box could not be read arms a guard: the restored prompt that shows up
// refuses the next send, and nothing is erased.
func TestSendRefusedAfterAStopThatCouldNotReadTheBoxBefore(t *testing.T) {
	pane := paneUnreadableRestored
	pre := true
	keys, _, has := runClaudeInterrupt(t, "echo live-check-3361 を実行して", func(esc int) string {
		if pre && esc == 0 {
			return paneHookUnreadable
		}
		return pane
	})
	pre = false
	if has || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
	if code := unprovenSend(t); code != http.StatusConflict {
		t.Fatalf("send status = %d, want 409", code)
	}
	pane = paneEmpty
	if code := unprovenSend(t); code != http.StatusOK {
		t.Fatalf("after the box was cleared: status = %d", code)
	}
}

// A draft the member typed before the stop and left there is not the stopped prompt's doing.
func TestSendAllowedWhenTheBoxHoldsOnlyWhatItHeldBeforeTheStop(t *testing.T) {
	keys, _, has := runClaudeInterrupt(t, "SLOW 再レビュー", func(int) string { return paneOwnDraft })
	if has || strings.Join(keys, ",") != "Escape" {
		t.Fatalf("keys = %v, restored present = %v", keys, has)
	}
	if code := unprovenSend(t); code != http.StatusOK {
		t.Fatalf("send status = %d, want 200", code)
	}
}

// A restored prompt next to a draft that was there before differs from the baseline: refused.
func TestSendRefusedWhenARestoredPromptReplacesTheDraft(t *testing.T) {
	_, _, _ = runClaudeInterrupt(t, "SLOW 再レビュー", func(esc int) string {
		if esc == 0 {
			return paneOwnDraft
		}
		return paneRestored
	})
	if code := unprovenSend(t); code != http.StatusConflict {
		t.Fatalf("send status = %d, want 409", code)
	}
}

// No reader finding a box (or a failed capture) is not proof the box is empty: the guard stays
// and neither a transient capture failure nor the passage of time lifts it.
func TestUnprovenGuardKeepsHoldingWhenTheBoxCannotBeRead(t *testing.T) {
	pane := "starting…\n"
	_, _, _ = runClaudeInterrupt(t, "x", func(int) string { return pane })
	if code := unprovenSend(t); code != http.StatusConflict {
		t.Fatalf("no box on screen: status = %d, want 409", code)
	}
	pane = ""
	if code := unprovenSend(t); code != http.StatusConflict {
		t.Fatalf("failed capture: status = %d, want 409", code)
	}
	pane = paneEmpty
	if code := unprovenSend(t); code != http.StatusOK {
		t.Fatalf("empty box: status = %d, want 200", code)
	}
}

// The guard has no expiry: a restored prompt in an unparsed frame is refused however late.
func TestUnprovenGuardDoesNotExpire(t *testing.T) {
	_, _, _ = runClaudeInterrupt(t, "x", func(esc int) string {
		if esc == 0 {
			return paneHookUnreadable
		}
		return paneUnreadableRestored
	})
	if code := unprovenSend(t); code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", code)
	}
}

// claudeComposer's last-"❯" read must not lift the guard: a multiline restored prompt whose last
// row is an indented "❯" reads empty there.
func TestUnprovenGuardNotLiftedByTheLaxReader(t *testing.T) {
	_, _, _ = runClaudeInterrupt(t, "x", func(esc int) string {
		if esc == 0 {
			return paneHookUnreadable
		}
		return rule + "\n❯ restored first line\n  ❯\n"
	})
	if code := unprovenSend(t); code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", code)
	}
}

// Cancelling a question card is a stop sent while the modal hides the box, so it arms the
// unproven-box guard. Under a wide-character title the empty box that follows must still lift it;
// read in runes it never did, and every send after the cancel was refused (issue #3408).
func TestSendAllowedAfterAStopOnAQuestionUnderAWideTitle(t *testing.T) {
	pane := paneQuestionModal
	_, _, _ = runClaudeInterrupt(t, "x", func(int) string { return pane })
	if _, armed := unprovenBoxes.Load("turn_reclaim"); !armed {
		t.Fatal("a stop on the question modal must arm the guard")
	}
	pane = paneWideTitledEmpty
	if code := unprovenSend(t); code != http.StatusOK {
		t.Fatalf("send status = %d, want 200", code)
	}
}

// A deferred lift removes only the stranded mark it read: a session marked again before the lift
// runs (armLateWatch marks without the session's terminal lock) stays marked.
func TestStrandedLiftKeepsANewerMark(t *testing.T) {
	t.Cleanup(clearStrandedPrompts)
	old := reclaimCapture
	reclaimCapture = func(string) string { return paneEmpty }
	t.Cleanup(func() { reclaimCapture = old })
	name := "stranded_newer"
	markStranded(name)
	blocks, lift := strandedPromptCheck(name, "%7")
	if blocks {
		t.Fatal("an empty box blocked")
	}
	markStranded(name)
	lift()
	if _, kept := strandedPrompts.Load(name); !kept {
		t.Fatal("the lift removed a mark set after its look")
	}
	_, lift = strandedPromptCheck(name, "%7")
	lift()
	if _, kept := strandedPrompts.Load(name); kept {
		t.Fatal("the lift left the mark it read")
	}
}

// styledBox is a capture-pane -e frame of claude's input box holding body, drawn the way
// claude 2.1.358 draws it.
func styledBox(body string) string {
	return "\x1b[38;5;244m" + rule + "\n\x1b[39m❯\u00a0" + body + "\n\x1b[0m\x1b[38;5;244m" + rule +
		"\n\x1b[39m  \x1b[38;5;211m⏵⏵ bypass permissions on\x1b[38;5;248m (shift+tab to cycle)\x1b[39m\n"
}

// A suggestion reads as an empty box; anything typed, restored or pasted stays a draft
// (issue #7307). The bodies were captured from claude 2.1.358, except the
// wrapped, full width and mixed ones; tmux 3.5a draws a full width row without its reset.
func TestWithoutComposerHint(t *testing.T) {
	wide := strings.Repeat("a", 38) // the box is 40 columns, "❯" and its space take two
	for name, tc := range map[string]struct {
		body  string
		empty bool
	}{
		"empty":              {"\x1b[7m \x1b[0m", true},
		"suggestion":         {"\x1b[2m修正コミット来たよ、確認して\x1b[0m", true},
		"cursor on it":       {"\x1b[7mT\x1b[0;2mry something\x1b[0m", true},
		"wrapped suggestion": {"\x1b[2mfirst row\x1b[0m\n  \x1b[2msecond row\x1b[0m", true},
		// The row reaches the pane's right edge, so its reset comes at the head of the next row.
		"full width":              {"\x1b[2m" + wide, true},
		"full width, wrapped":     {"\x1b[2m" + wide + "\n\x1b[0m  \x1b[2msecond row\x1b[0m", true},
		"full width, typed after": {"\x1b[2m" + wide + "\n\x1b[0m  typed\x1b[7m \x1b[0m", false},
		"faint carried over":      {"\x1b[2m" + wide + "\n  second row\x1b[0m", true},
		"typed in a true color":   {"\x1b[38;2;2;2;2mtyped\x1b[0m", false},
		"typed in color 2":        {"\x1b[38;5;2mtyped\x1b[0m", false},
		"one typed cell":          {"\x1b[7mT\x1b[0m", false},
		"restored prompt":         {"restored words here\x1b[7m \x1b[0m", false},
		"paste placeholder":       {"\x1b[7m[\x1b[0mPasted text #1 +50 lines]", false},
		"typed second row":        {"\x1b[2mfirst row\x1b[0m\n  typed\x1b[7m \x1b[0m", false},
	} {
		t.Run(name, func(t *testing.T) {
			got := withoutComposerHint(styledBox(tc.body))
			if strings.Contains(got, "\x1b") {
				t.Fatalf("escape sequences left in %q", got)
			}
			if composerEmpty(got) != tc.empty {
				t.Fatalf("composerEmpty = %v, want %v; frame %q", !tc.empty, tc.empty, got)
			}
		})
	}
	if got := withoutComposerHint(styledBox("restored words here\x1b[7m \x1b[0m")); !restoredDraft(got, "restored words here") {
		t.Fatalf("the restored prompt is not recognised in %q", got)
	}
}

// After a stop that left a guard armed, a box showing only a suggestion lets the next send out,
// read through the real capture. Typed text keeps refusing it.
func TestSendGoesOutOverASuggestionAfterAStop(t *testing.T) {
	const name = "stop_hint"
	arms := map[string]func(){
		"stranded": func() { markStranded(name) },
		"late":     func() { armLateWatch(name, "%7", "") },
		"unproven": func() { armUnprovenBox(name, "%7", "no box here\n") },
	}
	for guard, arm := range arms {
		for body, blocked := range map[string]bool{
			"\x1b[2m修正コミット来たよ、確認して\x1b[0m": false,
			"typed text\x1b[7m \x1b[0m":    true,
		} {
			t.Run(guard+"/"+body, func(t *testing.T) {
				bin := t.TempDir()
				frame := filepath.Join(bin, "frame")
				if err := os.WriteFile(frame, []byte(styledBox(body)), 0o644); err != nil {
					t.Fatal(err)
				}
				// Like tmux, the styles are there only when -e asks for them.
				script := "#!/bin/sh\ncase \"$*\" in\n*capture-pane*' -e '*) /bin/cat '" + frame + "' ;;\n" +
					"*capture-pane*) /bin/sed 's/\\x1b\\[[0-9;]*m//g' '" + frame + "' ;;\nesac\n"
				if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin)
				t.Cleanup(clearStrandedPrompts)
				t.Cleanup(func() { lateWatch.Delete(name) })
				arm()
				if got := composerBlocks(name, "%7", true); got != blocked {
					t.Fatalf("composerBlocks = %v, want %v", got, blocked)
				}
			})
		}
	}
}
