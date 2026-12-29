package sessionx

// Delivery verification (docs/log/38 addendum).
//
// A successful tmux send-keys means only that the keys reached the pane. If the CLI happens
// to be momentarily unable to accept them - right after a resume, before slash commands are
// registered; Enter swallowed by paste folding; a modal ignoring typed characters - the typed
// prompt vanishes silently and /input still returns 200. A person watching the Console
// notices and retypes, but an unattended path (the CP scheduler's reuse send) writes "fired"
// into its ledger on the strength of that 200: a false success recorded for a turn that never
// ran, and a gap the readiness gate alone did not close.
//
// So success is redefined here as evidence that a turn actually started:
//
//	evidence = a user turn was appended to claude's conversation jsonl (the primary record
//	           of submission)
//	         | the pane shows a running spinner (insurance against a delayed jsonl flush)
//
// It waits for that evidence, and if none appears it tries one round of self-healing -
// resend Enter (the draft is still there, so only Enter was eaten), then retype the whole
// prompt (the draft was swallowed too) - and returns delivery_unconfirmed if evidence is
// still missing. The CP scheduler records that as error: and notifies.
//
// Verification is opt-in, running only when the caller asks to confirm, so that UI slash
// commands that start no turn (/model) and human-watched Console sends keep their semantics.
// For a kind with no way to verify (a non-claude TUI) it is a no-op: "cannot verify" must not
// be confused with "delivery failed".

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agentreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/cursor"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// The Terminal lock covers the baseline, the one submit, and observation so another API
// send cannot supply the evidence. Keep this wait shorter than an interrupt's lock wait.
var claudeSubmitWindow = 8 * time.Second

// submitObservedClaudePrompt types a confirmed claude send and waits for claude to record its user
// turn. plan is the plan presentation the caller's dialog check passed (pendingPlanOf), for the
// look before the Enter.
func submitObservedClaudePrompt(ctx context.Context, w http.ResponseWriter, m session.Meta, pane, prompt, plan string, observe func(string, string) func() bool) bool {
	submitted := observe(session.UUID(m.Dir, m.Name), prompt)
	frame, err := tmuxx.Output("capture-pane", "-p", "-e", "-t", pane)
	draft, ready := claudeSubmitComposer(string(frame))
	if err != nil || !ready {
		httpx.WriteErr(w, http.StatusConflict, "composer_not_ready", "Claude's conversation composer is not ready. Check the terminal before sending again.")
		return false
	}
	if draft {
		httpx.WriteErr(w, http.StatusConflict, "composer_not_empty", "Claude's composer already holds a draft. Clear or submit it in the terminal before sending again.")
		return false
	}
	if ctx.Err() != nil {
		httpx.WriteErr(w, http.StatusRequestTimeout, "send_cancelled", "The request ended before the prompt was sent.")
		return false
	}
	teamsx.CloseRun(m.Name)
	if err := typeLineAndSubmitGuarded(&promptMarks{name: m.Name, prompt: prompt}, pane, nil, func() error { return dialogBeforeEnter(m.Name, pane, plan) }); err != nil {
		var refused *sendRefused
		if errors.As(err, &refused) {
			writeSendRefusal(w, refused, m.Kind)
			return false
		}
		httpx.WriteErr(w, http.StatusInternalServerError, "tmux_failed", err.Error())
		return false
	}
	if !slashCmdRe.MatchString(strings.TrimSpace(prompt)) {
		cancelStopArmOnNewPrompt(m.Name)
	}
	// Claude's hooks own the working state. The tmux exit status and the spinner can both
	// precede a user turn or belong to other work, so neither settles this send.
	if !awaitClaudeSubmit(ctx, submitted) {
		httpx.WriteErr(w, http.StatusBadGateway, "delivery_unconfirmed", "Claude did not record the prompt as a user turn within the observation window. Check the terminal before sending again.")
		return false
	}
	return true
}

func claudeSubmitComposer(styled string) (hasDraft, ready bool) {
	rows, plain := styledRows(styled)
	frame := strings.Join(plain, "\n")
	draft, _, promptRow, hasBox := claudeBoxAt(frame)
	if !hasBox || !tmuxx.ClaudeMainComposer(frame) {
		return false, false
	}
	return strings.TrimSpace(draft) != "" && !onlyComposerHint(rows, draft, promptRow), true
}

// styledRows splits a capture-pane -e frame into its rows, as captured and without the escape
// sequences.
func styledRows(styled string) (rows, plain []string) {
	rows = strings.Split(styled, "\n")
	plain = make([]string, len(rows))
	for i, row := range rows {
		plain[i] = agents.AnsiRe.ReplaceAllString(row, "")
	}
	return rows, plain
}

// onlyComposerHint reports that the box claudeBoxAt read (draft, promptRow) shows claude's ghost
// text and nothing else. The ghost text is faint. Claude 2.1.332 renders its first cell in reverse
// video while the cursor is at the start and paints the rest faint; an ordinary draft has visible
// text outside the faint span even if the cursor is at its start.
//
// The style is followed from the top of the frame, not read per row: tmux ends a row that reaches
// the pane's right edge without a reset and puts it at the head of the next row (measured on 3.5a).
func onlyComposerHint(rows []string, draft string, promptRow int) bool {
	var st cellStyle
	for _, row := range rows[:promptRow] {
		st.scan(row, nil)
	}
	first, faint, other := true, false, false
	see := func(r rune, st cellStyle) {
		switch {
		case unicode.IsSpace(r):
			return
		case st.faint:
			faint = true
		case !first || !st.reverse:
			other = true
		}
		first = false
	}
	before, after, _ := strings.Cut(rows[promptRow], "❯")
	st.scan(before, nil)
	st.scan(after, see)
	for _, row := range rows[promptRow+1 : promptRow+1+strings.Count(draft, "\n")] {
		st.scan(row, see)
	}
	return faint && !other
}

// cellStyle is the part of a cell's style onlyComposerHint needs.
type cellStyle struct{ faint, reverse bool }

// scan follows the style through row and calls see, when set, for each visible rune.
func (st *cellStyle) scan(row string, see func(rune, cellStyle)) {
	text := func(s string) {
		if see != nil {
			for _, r := range s {
				see(r, *st)
			}
		}
	}
	at := 0
	for _, loc := range agents.AnsiRe.FindAllStringIndex(row, -1) {
		text(row[at:loc[0]])
		st.apply(row[loc[0]:loc[1]])
		at = loc[1]
	}
	text(row[at:])
}

// apply follows one escape sequence; anything but an SGR sequence changes no style.
func (st *cellStyle) apply(seq string) {
	params, ok := strings.CutPrefix(seq, "\x1b[")
	if !ok || !strings.HasSuffix(params, "m") {
		return
	}
	ps := strings.Split(strings.TrimSuffix(params, "m"), ";")
	for i := 0; i < len(ps); i++ {
		switch ps[i] {
		case "", "0":
			*st = cellStyle{}
		case "2":
			st.faint = true
		case "22":
			st.faint = false
		case "7":
			st.reverse = true
		case "27":
			st.reverse = false
		case "38", "48", "58": // a color's own parameters: 38;5;N or 38;2;R;G;B
			if i+1 < len(ps) && ps[i+1] == "2" {
				i += 4
			} else {
				i += 2
			}
		}
	}
}

func awaitClaudeSubmit(ctx context.Context, submitted func() bool) bool {
	ctx, cancel := context.WithTimeout(ctx, claudeSubmitWindow)
	defer cancel()
	poll := time.NewTicker(deliveryPoll)
	defer poll.Stop()
	for {
		if submitted() {
			return true
		}
		select {
		case <-ctx.Done():
			return ctx.Err() == context.DeadlineExceeded && submitted()
		case <-poll.C:
		}
	}
}

// The evidence waits. Variables so tests shorten them.
var (
	// deliveryConfirmWindow is how long the first evidence wait runs. A healthy claude
	// appends the user line in <1s; the window is generous for a cold resume on a busy
	// host, because a premature retry is worse than a slow confirm.
	deliveryConfirmWindow = 12 * time.Second
	// deliveryRetryWindow is the evidence wait after the one self-heal attempt.
	deliveryRetryWindow = 12 * time.Second
	deliveryPoll        = 500 * time.Millisecond
)

const (
	// deliveryQueuedGrace is how long a prompt claude has only enqueued may still turn into a
	// started turn before it is reported held. An idle claude can write the enqueue and the
	// user line back to back; a busy one holds it for minutes, and waiting out the whole
	// window for that would only delay the sender.
	deliveryQueuedGrace = 2 * time.Second
)

// deliverySnapshot is the pre-typing evidence baseline. logs == nil means this kind has no
// verification primitive (confirmPromptDelivery is then a no-op and reports success).
type deliverySnapshot struct {
	logs      map[string]int64 // conversation jsonl sizes (the primary record, read as a delta)
	subagents map[string]int64 // background agent transcripts (to detect a misdelivery)
	paneBusy  bool             // was the pane already working before we typed?
}

// deliveryBaseline snapshots the session's conversation log sizes before typing, so
// "a user turn was appended" is checkable afterward. claude only for now — the other
// TUI kinds have no equally cheap submit ground-truth, and today's unattended senders
// (the CP scheduler reuse send) target claude sessions.
//
// paneBusy is part of the baseline too: the spinner is used as evidence that OUR prompt
// started a turn, so it proves nothing if it was already spinning beforehand (a previous
// turn, or a background agent).
func deliveryBaseline(m session.Meta) deliverySnapshot {
	b, ok := agentreg.Lookup(NormalizeKind(m.Kind))
	if !ok {
		return deliverySnapshot{}
	}
	d, ok := b.(agents.DeliveryBaseliner)
	if !ok {
		return deliverySnapshot{}
	}
	logs, subagents := d.DeliveryBaseline(session.UUID(m.Dir, m.Name))
	return deliverySnapshot{logs: logs, subagents: subagents, paneBusy: deliveryPaneBusy(m.Name)}
}

// deliveryPaneBusy is the spinner read of delivery verification. A variable so tests stub it.
var deliveryPaneBusy = tmuxx.IsBusy

// deliveryEvidenced reports how far the prompt provably got. The jsonl half also catches
// a turn that already FINISHED between polls (the user line persists). The queued case
// (typed mid-turn: claude holds the prompt in memory and replays it later) is PromptQueued:
// received, but not started, and lost if the pane is killed before the replay.
//
// The spinner is kept only as insurance against a delayed jsonl flush, and does not count
// when the baseline was already busy: that rotation has nothing to do with our prompt.
// Measured: the spinner on screen was a background subagent's, and an instruction that never
// reached the main conversation was judged delivered.
//
// Nor does it count once the log gained a user line that is not ours (PromptStateSince already
// passed over it): a turn claude started itself is running, such as the task notification a
// resumed session replays, and the spinner is that turn's (#2741).
func deliveryEvidenced(m session.Meta, base deliverySnapshot, prompt string) claude.PromptState {
	sid := session.UUID(m.Dir, m.Name)
	st := claude.PromptStateSince(sid, base.logs, prompt)
	if st == claude.PromptAbsent && !base.paneBusy && deliveryPaneBusy(m.Name) &&
		!claude.UserTurnAppendedSince(sid, base.logs) {
		return claude.PromptStarted
	}
	return st
}

// awaitDeliveryEvidence polls until the prompt started a turn (PromptStarted), or is only
// queued once deliveryQueuedGrace has passed (PromptQueued), or the window ends with no
// evidence (PromptAbsent).
func awaitDeliveryEvidence(m session.Meta, base deliverySnapshot, prompt string, window time.Duration) claude.PromptState {
	deadline := time.Now().Add(window)
	var queuedUntil time.Time
	for {
		switch st := deliveryEvidenced(m, base, prompt); st {
		case claude.PromptStarted:
			return st
		case claude.PromptQueued:
			if queuedUntil.IsZero() {
				queuedUntil = time.Now().Add(deliveryQueuedGrace)
			}
			if time.Now().After(queuedUntil) {
				return st
			}
		}
		if time.Now().After(deadline) {
			if queuedUntil.IsZero() {
				return claude.PromptAbsent
			}
			return claude.PromptQueued
		}
		time.Sleep(deliveryPoll)
	}
}

// confirmPromptDelivery blocks until the just-typed prompt provably started a turn,
// self-healing once if it did not. nil = confirmed (or unverifiable kind). held reports a
// prompt claude has only queued behind a running turn: received, no turn yet, never retyped
// (a retype would queue it twice). plan is the plan presentation the send's dialog check passed
// ("" for none): the retry looks again before its Enter (dialogBeforeEnter), and the state a
// decided plan left behind must not read as a dialog opened since.
func confirmPromptDelivery(m session.Meta, pane, prompt string, base deliverySnapshot, plan string) (held bool, err error) {
	if base.logs == nil {
		return false, nil
	}
	// Compare what was actually typed: typePromptText shapes the prompt for claude (held bidi
	// controls removed, image paths quoted), which is what the transcript and the composer
	// then hold. Retyping it is safe because the shaping is idempotent.
	prompt = claude.ShapePrompt(prompt)
	if st := awaitDeliveryEvidence(m, base, prompt, deliveryConfirmWindow); st != claude.PromptAbsent {
		return st == claude.PromptQueued, nil
	}
	// Misdelivery: if the prompt landed in a background agent's transcript, the pane's input
	// box was bound to that agent rather than to the main conversation (the agents view).
	// Self-healing from here would only fire the same interruption at the agent again, so fail
	// without resending. The pre-typing guard (agents_view in session_input.go) normally catches
	// this; the check here is the last line of defence when a changed rail rendering lets the
	// guard through.
	if claude.SubagentReceivedSince(session.UUID(m.Dir, m.Name), base.subagents, prompt) {
		return false, fmt.Errorf("prompt was delivered to a background agent, not the session " +
			"(the pane's input box was bound to an agent); return the pane to the main conversation and resend")
	}
	// Self-healing. The draft still in the composer means only the submit was lost, so
	// resend Enter (safe: if it was submitted after all, Enter on an empty composer is a
	// no-op). The draft gone as well means the whole line was swallowed, so retype and submit
	// it again. Retyping over a draft that is still there is what must never happen: the
	// retyped copy is appended to it and one turn carries the prompt twice (measured on a
	// work-item launch, where claude 2.1.282 held a multi-line draft for review).
	if promptDraftVisible(tmuxx.CapturePane(session.TmuxName(m.Name)), prompt) {
		if err := dialogBeforeEnter(m.Name, pane, plan); err != nil {
			return false, err
		}
		log.Printf("delivery: %s composer still holds the prompt — resending Enter", m.Name)
		_ = tmuxx.Cmd("send-keys", "-t", pane, "Enter").Run()
	} else {
		log.Printf("delivery: %s prompt vanished without a turn — retyping", m.Name)
		if err := typeLineAndSubmitGuarded(&promptMarks{name: m.Name, prompt: prompt}, pane, nil, func() error { return dialogBeforeEnter(m.Name, pane, plan) }); err != nil {
			return false, fmt.Errorf("delivery retry: %w", err)
		}
	}
	if st := awaitDeliveryEvidence(m, base, prompt, deliveryRetryWindow); st != claude.PromptAbsent {
		return st == claude.PromptQueued, nil
	}
	return false, fmt.Errorf("prompt did not become a turn (no user turn appended, pane not working)")
}

// withdrawOptimisticWorking takes back the "working" a send wrote on typing (submitPromptTUI)
// once delivery_unconfirmed has shown no turn started: left in place, the status reads working
// for a session that sits idle, and a sender polling it takes the lost message for one being
// worked on (#2741). It writes the unknown idle the SessionStart reset writes, never a turn
// end, and only when the record is still the one the send wrote (workingRev, returned by that
// write itself) and the pane was not already busy before the send, when working is the truth.
func withdrawOptimisticWorking(m session.Meta, base deliverySnapshot, workingRev string) {
	if base.paneBusy || workingRev == "" || deliveryPaneBusy(m.Name) {
		return
	}
	sid := session.UUID(m.Dir, m.Name)
	// PersistIf gives way on a lock it could not take within lockWait, or on a holder stalled past
	// lockWait/2 (a loaded host). Neither is the record having moved on: the working this send
	// wrote is still there, and giving up would leave it standing for an idle session. Only a
	// record whose Rev changed (a hook's write) ends the attempts; an unreadable or missing record
	// does not, because Read cannot tell a transient error from a deletion and PersistIf's own
	// check under the lock decides. The count bounds the rest.
	for i := 0; i < withdrawAttempts; i++ {
		if persistIfRev(sid, "idle", workingRev, true) {
			return
		}
		if st, ok := status.Read(sid); ok && st.Rev != workingRev {
			return
		}
	}
	log.Printf("delivery: %s still working (rev %s) after %d withdrawal attempts, leaving it standing", m.Name, workingRev, withdrawAttempts)
}

// withdrawAttempts bounds the retries of a withdrawal that gave way without the record changing.
const withdrawAttempts = 3

// persistIfRev is status.PersistIf; a variable so a test can force the give-way.
var persistIfRev = status.PersistIf

// promptDraftVisible reports whether the captured pane still shows the typed prompt as
// an unsubmitted composer draft, or claude is holding it for review. Best-effort pane
// heuristics, biased towards true: a false positive only costs a harmless extra Enter
// (no-op on an empty composer), a false negative costs a retype appended to the draft.
//
// The draft is looked for in claude's composer — from its last "❯" line down to the rule
// under it — rather than in a fixed tail, because a multi-line draft pushes its first line
// above any fixed tail (a 5-line work-item prompt plus the footer did). Whitespace is
// ignored on both sides, so a line the composer wrapped at pane width still matches. With
// no composer on screen it falls back to the last few lines.
//
// Either end of the prompt counts. The composer keeps the cursor in view, so on a short pane
// a long draft is scrolled and only its END is on screen (measured at 80x23: the 5-line
// work-item prompt showed from its second wrapped line on, so the head alone never matched).
func promptDraftVisible(captured, prompt string) bool {
	head, tail := promptEnds(prompt)
	if head == "" || captured == "" {
		return false
	}
	draft, above, ok := claudeComposer(captured)
	if !ok {
		t := squashSpace(agents.PaneTail(captured, 6))
		return strings.Contains(t, head) || strings.Contains(t, tail)
	}
	// claude 2.1.282 strips invisible characters from typed input and then HOLDS the draft
	// ("Removed 1 invisible character · review and press Enter to send"); the Enter that
	// arrived with the text does not submit it. The notice sits just above the composer.
	if strings.Contains(above, "press Enter to send") {
		return true
	}
	// A draft claude folded into a paste placeholder does not show its text.
	if strings.Contains(draft, "[Pasted text") {
		return true
	}
	d := squashSpace(draft)
	return strings.Contains(d, head) || strings.Contains(d, tail)
}

// promptEnds returns the first and last 12 non-space runes of the prompt's first and last
// non-blank lines: short enough to survive a wrap, and each a line claude draws verbatim.
func promptEnds(prompt string) (head, tail string) {
	var lines []string
	for _, l := range strings.Split(prompt, "\n") {
		if l = squashSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return "", ""
	}
	h, t := []rune(lines[0]), []rune(lines[len(lines)-1])
	if len(h) > 12 {
		h = h[:12]
	}
	if len(t) > 12 {
		t = t[len(t)-12:]
	}
	return string(h), string(t)
}

// claudeComposer splits a captured claude pane around its composer: draft is the last "❯"
// line through the line before the rule below it, above is the first non-blank line above
// the composer's top rule (where claude prints notices about the draft). ok is false when
// no "❯" line is on screen.
func claudeComposer(captured string) (draft, above string, ok bool) {
	lines := strings.Split(captured, "\n")
	top := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "❯") {
			top = i
			break
		}
	}
	if top < 0 {
		return "", "", false
	}
	end := len(lines)
	for i := top + 1; i < len(lines); i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "─") {
			end = i
			break
		}
	}
	draft = strings.TrimPrefix(strings.TrimSpace(strings.Join(lines[top:end], "\n")), "❯")
	// Skip the composer's top rule, then take the next non-blank line.
	sawRule := false
	for i := top - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		if !sawRule && strings.HasPrefix(t, "─") {
			sawRule = true
			continue
		}
		above = t
		break
	}
	return draft, above, true
}

// squashSpace drops every whitespace rune (NBSP included: claude draws "❯\u00a0").
func squashSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// sourceConfirmWindow bounds confirmSourceSubmit; a variable so tests shorten it. It is the same
// wait as claudeSubmitWindow, which the callers' timeouts already allow for.
var sourceConfirmWindow = 8 * time.Second

// confirmSourceSubmit verifies a confirm send for a kind that can look for this prompt in its own
// source (agents.LiveStateTraits.PromptSeen: opencode Terminal). confirmed is true when the source
// holds the prompt, and when there is nothing to check: a kind without it, or a send that left no
// prompt to look for (a slash command, claude's observed submit). confirmed=false with a nil error
// means the source cannot say: not a lost delivery, and not a confirmed one either. The error means
// "not seen yet", no more: it writes no state, since the input may still land, and the list poll
// flags the record after InputWindow (reconcileInputDelivery). Nothing is retyped.
func confirmSourceSubmit(ctx context.Context, m session.Meta, sent typedSend) (confirmed bool, err error) {
	seenBy := liveStateTraits(m.Kind).PromptSeen
	if seenBy == nil || sent.prompt == "" {
		return true, nil
	}
	deadline := time.Now().Add(sourceConfirmWindow)
	for {
		seen, known := seenBy(m, sent.at, sent.prompt)
		if seen {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			if !known {
				return false, nil
			}
			return false, fmt.Errorf("the prompt has not reached the conversation after %s; check the terminal before sending again", sourceConfirmWindow)
		}
		select {
		case <-ctx.Done():
			return false, nil // the caller gave up; the list poll still judges it
		case <-time.After(deliveryPoll):
		}
	}
}

// initialSourceWindow is how long a create's initial prompt waits for its kind's own source to
// show it. A variable so tests shorten it.
var initialSourceWindow = 15 * time.Second

// initialPromptReader returns the read that settles a create's initial prompt from the kind's own
// source, for a kind that has no conversation log to diff (deliveryBaseline): the prompt's text in
// the source (opencode's store, codex's rollout, copilot's events.jsonl, the agy and cursor
// transcripts) or the input's own line
// after the mark taken before typing. It is nil when there is nothing to read: a kind without one, or a slash
// command, which starts no turn and leaves nothing to find. The read returns true once the source
// shows the prompt; false is "cannot tell" as much as "not seen", so the caller settles unknown
// then, never failed: typing succeeded and a later turn may still show.
func initialPromptReader(m session.Meta, pre turnMarkBaseline, typedAt time.Time, sourceMark, prompt string) func() bool {
	if slashCmdRe.MatchString(strings.TrimSpace(prompt)) {
		return nil
	}
	t := initialPromptTraits(m.Kind)
	if initialSourceRead(t, m, pre, typedAt, sourceMark, prompt) == nil {
		return nil
	}
	return func() bool { return awaitInitialPromptInSource(t, m, pre, typedAt, sourceMark, prompt) }
}

// initialPromptTraits is the kind's live-state traits narrowed to the reads checked against a
// create's first prompt. InputSeen counts any user line after the mark, which is the prompt's only
// where the session is new and its source was seen to behave so (InputSeenFirstPrompt); another kind's mark can
// belong to an existing conversation or miss the new line, so it stays out (#6639).
func initialPromptTraits(kind string) agents.LiveStateTraits {
	t := liveStateTraits(kind)
	if !t.InputSeenFirstPrompt {
		t.InputSeen = nil
	}
	return t
}

// initialSourceRead picks the one read of a source, nil for none. The kind's read for a first
// prompt comes before PromptSeen, which serves later sends and so accepts more.
func initialSourceRead(t agents.LiveStateTraits, m session.Meta, pre turnMarkBaseline, typedAt time.Time, sourceMark, prompt string) func() (seen, known bool) {
	switch {
	case t.InitialPromptSeen != nil && prompt != "" && !typedAt.IsZero():
		return func() (bool, bool) { return t.InitialPromptSeen(m, typedAt, sourceMark, prompt) }
	case t.PromptSeen != nil && prompt != "":
		return func() (bool, bool) { return t.PromptSeen(m, typedAt, prompt) }
	case t.InputSeen != nil && pre.ok:
		return func() (bool, bool) { return t.InputSeen(m, pre.mark) }
	}
	return nil
}

// initialPromptTaken is the one-shot read of a launch prompt's own text in the kind's source, for the
// launch nudge: nil for a kind that has none (its nudge then rests on the composer alone). Only the
// text-matching read (InitialPromptSeen) counts: InputSeen is any user line after the mark, which a
// member's later input is as well, so it must not hold a nudge back.
func initialPromptTaken(m session.Meta, metaOK bool, typedAt time.Time, sourceMark, prompt string) func() bool {
	if !metaOK || typedAt.IsZero() || prompt == "" || slashCmdRe.MatchString(strings.TrimSpace(prompt)) {
		return nil
	}
	read := liveStateTraits(m.Kind).InitialPromptSeen
	if read == nil {
		return nil
	}
	return func() bool {
		seen, _ := read(m, typedAt, sourceMark, prompt)
		return seen
	}
}

// awaitInitialPromptInSource polls the source for up to initialSourceWindow.
func awaitInitialPromptInSource(t agents.LiveStateTraits, m session.Meta, pre turnMarkBaseline, typedAt time.Time, sourceMark, prompt string) bool {
	seenIn := initialSourceRead(t, m, pre, typedAt, sourceMark, prompt)
	if seenIn == nil {
		return false
	}
	deadline := time.Now().Add(initialSourceWindow)
	for {
		if seen, _ := seenIn(); seen {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(min(deliveryPoll, time.Until(deadline)))
	}
}

const (
	// A cursor Terminal send is watched for cursorSubmitPolls reads, cursorSubmitPoll apart,
	// after its Enter. cursor takes a prompt it will refuse for about a second (the composer
	// empties, a spinner shows) and hands it back at 1.0-1.4 s (measured on 2026.10.16, Free
	// plan, named model); neither the pane nor the JSONL shows a started turn earlier than
	// that, so a normal send waits the whole window too. Short enough that a sender is not held
	// up, long enough for a slow host.
	cursorSubmitPoll  = 250 * time.Millisecond
	cursorSubmitPolls = 10 // 10 x 250 ms
)

// cursorCapture and cursorSleep are the pane read and the wait of confirmCursorSubmit, swapped
// by its tests.
var (
	cursorCapture = tmuxx.CapturePaneStyled
	cursorSleep   = time.Sleep
)

// isCursorTerminal reports whether m is a cursor session driven through its TUI, the only kind
// whose rejected submit confirmCursorSubmit can see.
func isCursorTerminal(m session.Meta) bool {
	if m.DriverKind() == session.DriverManaged {
		return false
	}
	if a, ok := agentreg.Lookup(NormalizeKind(m.Kind)); ok {
		if c, ok := a.(agents.SubmitRejectionConfirmer); ok {
			return c.ConfirmsTerminalSubmit()
		}
	}
	return false
}

// confirmCursorSubmit reports whether the cursor TUI handed the just-submitted prompt back:
// the text is in the composer again and cursor printed an error under it (a model the plan
// cannot use). held is true then, with reason set to the TUI's error text, and the draft is
// left alone: a retype would append to it, and the cause is not one a retry fixes.
//
// Fails toward "delivered" on anything it does not recognise: an unreadable pane, no composer
// on screen, a draft that went away. A draft that stays without an error row for the whole
// window is held too (Enter lost), with no reason. Only a draft seen on two polls in a row
// counts, because a send in flight shows the draft for a moment.
func confirmCursorSubmit(m session.Meta, prompt string) (held bool, reason string) {
	head, tail := promptEnds(prompt)
	if head == "" {
		return false, ""
	}
	tn := session.TmuxName(m.Name)
	streak := 0
	for poll := 1; ; poll++ {
		cursorSleep(cursorSubmitPoll)
		pane := cursorCapture(tn)
		if cursor.ComposerHolds(pane, head, tail) {
			streak++
			reason = cursor.SubmitError(pane)
			if streak >= 2 && reason != "" {
				return true, reason
			}
		} else {
			streak, reason = 0, ""
		}
		if poll >= cursorSubmitPolls {
			return streak >= 2, reason
		}
	}
}
