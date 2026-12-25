//go:build contract

// Live TUI contract probe for plan approval - Tier 2 (run from claude-tui-contract.yml).
//
// What it protects: the badge on the Console's plan card agrees with the real outcome. This
// has broken twice, and both times the unit tests stayed green:
//   - reject was bound to a fixed key position (Down x3) and wrapped around to Yes on a short
//     menu, so a reject became an approval;
//   - the approval result grew to carry the whole plan body, and the keyword check picked up
//     the word "reject" out of that body, badging an approval as rejected.
//
// The live probe covers decisions and their transcript results:
//
//	Reject the first plan through the chat button and require a rejection for its call ID.
//	A. The premise behind the approve key - the default row (❯) of the ExitPlanMode menu is
//	   always "Yes". Production approves by pressing Enter, i.e. by choosing the default, so
//	   the day the default stops being Yes the approve button stops approving. Checked
//	   against the live TUI, not a fixed capture under testdata.
//	B. How the outcome text is read - approve for real and confirm the Answer that
//	   production's transcript read returns reads as approved and has not swallowed the plan
//	   body.
//
// Cost: two short plans and one move after approval.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

const (
	planModalWait   = 4 * time.Minute
	planOutcomeWait = 3 * time.Minute
	planApproveWait = 30 * time.Second
)

// A tiny request that only makes claude produce a plan. In plan mode it stops at
// ExitPlanMode asking for a decision, and the work after approval is a single file.
const planContractPrompt = "Plan only: propose creating a file notes.txt whose single line is the word tmux. " +
	"Keep the plan to two short bullets and present it for approval now."

// planMenuLineRe matches an ExitPlanMode option row. Same shape as in
// tmuxx/plan_approval_test.go, which locks fixed captures; this one runs against live frames.
var planMenuLineRe = regexp.MustCompile(`^(❯\s+)?([0-9]+)\.\s+(.*\S)\s*$`)

type planMenuOption struct {
	n         int
	label     string
	isDefault bool
}

func parseLivePlanMenu(capture string) []planMenuOption {
	var opts []planMenuOption
	for _, ln := range strings.Split(capture, "\n") {
		m := planMenuLineRe.FindStringSubmatch(strings.TrimSpace(ln))
		if m == nil {
			continue
		}
		n := 0
		_, _ = fmt.Sscanf(m[2], "%d", &n)
		opts = append(opts, planMenuOption{n: n, label: m[3], isDefault: m[1] != ""})
	}
	return opts
}

func TestClaudePlanApprovalContractLive(t *testing.T) {
	for _, bin := range []string{"tmux", "claude"} {
		if _, err := exec.LookPath(bin); err != nil {
			requireTUIContract(t, false, fmt.Sprintf("%s is not on PATH: %v", bin, err))
		}
	}
	if v, err := exec.Command("claude", "--version").Output(); err == nil {
		t.Logf("claude version: %s", strings.TrimSpace(string(v)))
	}
	requireTUIContract(t, os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "" || os.Getenv("ANTHROPIC_API_KEY") != "",
		"set CLAUDE_CODE_OAUTH_TOKEN or ANTHROPIC_API_KEY for the isolated plan contract")

	// Install the real hook with a private config and state directory. Running it through the
	// Agent binary also checks that the CLI sends the tool_use_id on stdin before the dialog.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	hookBin := filepath.Join(home, "workspace-agent")
	if out, err := exec.Command("go", "build", "-o", hookBin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build hook executable: %v\n%s", err, out)
	}
	t.Setenv("AF_AGENT_INSTALLED_BIN", hookBin)
	claude.EnsureStatusHooks()

	name := fmt.Sprintf("contract-plan-%d", os.Getpid())
	sock := fmt.Sprintf("af-plan-contract-%d", os.Getpid())
	t.Setenv("AF_TMUX_SOCKET", sock)
	defer func() {
		_ = tmuxx.Cmd("kill-server").Run()
		time.Sleep(750 * time.Millisecond)
	}()

	// Use production's launch plan unchanged: the plan-mode flags and the folder trust both
	// go through the production path.
	meta := session.Meta{Name: name, Dir: t.TempDir(), Kind: session.KindClaude, Mode: "plan"}
	if err := session.WriteMetaChecked(meta); err != nil {
		t.Fatal(err)
	}
	agent := claude.New()
	launch, err := agent.BuildLaunch(meta, agents.LaunchOpts{})
	if err != nil {
		t.Fatalf("BuildLaunch: %v", err)
	}
	tn := session.TmuxName(name)
	// The chat button's screen-checked path uses this marker to find the launch pane.
	program := launch.Program + " # " + session.ExitRecorder(name)
	if out, err := tmuxx.Cmd("new-session", "-d", "-s", tn, "-x", "200", "-y", "50", "-c", launch.Cwd,
		"-e", "AF_SESSION_NAME="+name, program).CombinedOutput(); err != nil {
		t.Fatalf("tmux new-session: %v: %s", err, out)
	}

	// Composer readiness uses the same check as the Console's launch seed. We started in plan
	// mode, so the mode chip should read Plan; if it does not, --permission-mode is being
	// treated differently.
	deadline := time.Now().Add(tuiContractReadyWait)
	mode := ""
	for time.Now().Before(deadline) {
		// Always select the row before pressing Enter on a startup dialog. Upstream swaps the
		// default around at will, and on 2.1.248 the trust dialog defaulted to "No, exit", so
		// a blind Enter ends the session. Production launches with
		// --allow-dangerously-skip-permissions, so seeing this confirmation is normal in an
		// environment where no ack has been stored.
		frame := tmuxx.CapturePane(tn)
		switch {
		case strings.Contains(frame, "Bypass Permissions mode") && strings.Contains(frame, "Yes, I accept"):
			chooseDialogRow(t, tn, "Yes, I accept")
			time.Sleep(2 * time.Second)
			continue
		case strings.Contains(frame, "trust this folder") || strings.Contains(frame, "Do you trust the files"):
			chooseDialogRow(t, tn, "Yes, I trust")
			time.Sleep(2 * time.Second)
			continue
		}
		if mode = sessionx.PaneMode(session.KindClaude, tn); mode != "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if mode == "" {
		t.Fatalf("composer was not recognized within %s\npane:\n%s", tuiContractReadyWait, tmuxx.CapturePane(tn))
	}
	if !strings.EqualFold(mode, "Plan") {
		t.Errorf("mode chip = %q, want Plan - the plan-mode launch flags may have changed", mode)
	}

	prompt := func(text string) {
		t.Helper()
		if out, err := tmuxx.Cmd("send-keys", "-t", tn, "-l", text).CombinedOutput(); err != nil {
			t.Fatalf("send prompt: %v: %s", err, out)
		}
		time.Sleep(time.Second)
		if out, err := tmuxx.Cmd("send-keys", "-t", tn, "Enter").CombinedOutput(); err != nil {
			t.Fatalf("submit prompt: %v: %s", err, out)
		}
	}
	prompt(planContractPrompt)
	sid := session.UUID(meta.Dir, meta.Name)

	// --- Before A: a rejected plan, for the chat's plan buttons --------------------
	// The hook identifies the call while its dialog is up. The transcript must rule out the old
	// call before the second dialog can be answered with its own buttons.
	openCall := func(which, previous string) (id string) {
		t.Helper()
		for end := time.Now().Add(planModalWait); ; time.Sleep(200 * time.Millisecond) {
			if claude.ReadPlanDialog(tmuxx.CapturePane(tn)).Up {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("the %s plan's dialog never came up\npane:\n%s", which, tmuxx.CapturePane(tn))
			}
		}
		up := time.Now()
		for ; time.Since(up) < 10*time.Second; time.Sleep(100 * time.Millisecond) {
			record := status.PendingPlanID(sid)
			call, ok := strings.CutPrefix(record, "call:")
			if !ok || call == "" || call == previous {
				continue
			}
			id = call
			if open, _ := claude.PlanCallState(sid, id); open {
				var c claude.PlanCall
				for _, ln := range claude.TranscriptLines(sid) {
					c.Add(ln)
				}
				if c.Latest == id {
					t.Logf("the %s plan's call %s reads as open and is on file %s after its dialog was seen", which, id, time.Since(up))
				} else {
					t.Logf("the %s plan's hook call %s reads as open before its transcript record (latest call: %q)", which, id, c.Latest)
				}
				return id
			}
		}
		lines, path, matched := claude.TranscriptRead(sid)
		hookAt, _ := status.PendingPlanAt(sid)
		t.Fatalf("the %s plan's call (%q) does not read as open while its dialog is up\n"+
			"sid=%s\npending=%q at %s\ntranscripts=%q\nread=%s (%d records)\nrecords mentioning ExitPlanMode:\n%s\npane:\n%s",
			which, id, sid, status.PendingPlanID(sid), hookAt.Format(time.RFC3339Nano), matched, path, len(lines), planRecordDump(lines), tmuxx.CapturePane(tn))
		return ""
	}
	first := openCall("first", "")
	// The first rendered frame can precede the dialog's key handler. Leave the
	// dialog up through a render before testing how a waiting plan takes Escape.
	time.Sleep(time.Second)
	rejectedAt := time.Now()
	feedback, err := sessionx.RejectChatPlanForContract(name, "call:"+first)
	if err != nil {
		t.Fatalf("reject from chat: %v", err)
	}
	t.Logf("chat rejection response: %s", feedback)
	requireLivePlanRejection(t, tn, sid, first, rejectedAt)
	prompt("Present the same plan for approval again now, unchanged.")
	second := openCall("second", first)
	// --- A: confirm on the live menu that the default is always Yes ----------------
	var opts []planMenuOption
	deadline = time.Now().Add(planModalWait)
	for time.Now().Before(deadline) {
		frame := tmuxx.CapturePane(tn)
		if o := parseLivePlanMenu(frame); len(o) >= 2 && hasYesRow(o) {
			opts = o
			t.Logf("ExitPlanMode modal:\n%s", frame)
			// A chat button types its key only when this reads the dialog (answerClaudePlan).
			for _, width := range []string{"200", "80", "50"} {
				if out, err := tmuxx.Cmd("resize-window", "-t", tn, "-x", width, "-y", "50").CombinedOutput(); err != nil {
					t.Fatalf("resize to %s: %v: %s", width, err, out)
				}
				time.Sleep(time.Second)
				if out, err := tmuxx.Cmd("display-message", "-p", "-t", tn, "#{pane_width}").Output(); err != nil || strings.TrimSpace(string(out)) != width {
					t.Fatalf("pane width %q after resizing to %s (%v)", out, width, err)
				}
				frame := tmuxx.CapturePane(tn)
				d := claude.ReadPlanDialog(frame)
				if !d.Up || !d.Approves {
					t.Errorf("ReadPlanDialog does not recognize the live dialog at width %s: the chat's plan "+
						"buttons stop working once the permission prompt is recorded\npane:\n%s", width, frame)
				} else {
					t.Logf("width %s:\n%s", width, frame)
				}
			}
			_ = tmuxx.Cmd("resize-window", "-t", tn, "-x", "200", "-y", "50").Run()
			time.Sleep(time.Second)
			break
		}
		time.Sleep(time.Second)
	}
	if opts == nil {
		t.Fatalf("no plan approval modal appeared within %s (the model never called ExitPlanMode, "+
			"or the modal changed shape)\npane:\n%s", planModalWait, tmuxx.CapturePane(tn))
	}
	def := -1
	for i, o := range opts {
		if o.isDefault {
			def = i
		}
	}
	if def < 0 {
		t.Fatalf("no default row (❯) found - production approves by Enter, i.e. by taking the "+
			"default, so there is no telling what would be chosen:\n%+v", opts)
	}
	if !isYesLabel(opts[def].label) {
		t.Fatalf("the default row is not Yes: %q. The Console's approve button (Enter) now "+
			"picks something other than approve - revisit PLAN_APPROVE_KEYS in planDecision.ts\n%+v", opts[def].label, opts)
	}
	t.Logf("approve-key premise OK: default = %q (%d options)", opts[def].label, len(opts))

	// The same keystroke production approves with (PLAN_APPROVE_KEYS = ["Enter"] in planDecision.ts).
	//
	// Then confirm the modal actually closed. A single blind Enter has been seen not to register
	// (2026-09-05): the run failed three minutes later at part B with "the plan never appeared in
	// the transcript", i.e. a harness flake wearing a contract break's costume, and the same
	// version passed on the re-run. Re-send once and, if it is still up, say which of the two it
	// is - part B can then be trusted to mean what it says.
	approve := func() {
		if out, err := tmuxx.Cmd("send-keys", "-t", tn, "Enter").CombinedOutput(); err != nil {
			t.Fatalf("approve: %v: %s", err, out)
		}
	}
	approve()
	if !waitPlanMenuGone(tn, planApproveWait) {
		t.Logf("the approval keystroke did not close the modal within %s - re-sending Enter once", planApproveWait)
		approve()
		if !waitPlanMenuGone(tn, planApproveWait) {
			t.Fatalf("the approval modal is still up after two Enters (%s). Production approves with "+
				"Enter alone (PLAN_APPROVE_KEYS in planDecision.ts), so a reproducible failure here "+
				"means the approve button no longer approves\npane:\n%s",
				2*planApproveWait, tmuxx.CapturePane(tn))
		}
	}

	if frame := tmuxx.CapturePane(tn); claude.ReadPlanDialog(frame).Up {
		t.Errorf("ReadPlanDialog still reports the dialog after it closed\npane:\n%s", frame)
	}

	// --- B: classify the outcome text through production's read path ---------------
	// Read exactly as /messages does: pick it up with CollectTurns (resolution within the
	// window) and, when that is empty, fill in from CollectInteractionAnswers (the qid →
	// outcome map over the whole transcript), as the Console does. claude has no generic
	// Agent.Transcript - package main's /messages calls these two directly - so calling the
	// same two here is the production path.
	var part *transcript.Part
	var lines [][]byte
	outcome, errored := "", false
	deadline = time.Now().Add(planOutcomeWait)
	for time.Now().Before(deadline) && outcome == "" {
		lines = claude.TranscriptLines(sid)
		turns := claude.CollectTurns(lines, 0, len(lines))
		answers := claude.CollectInteractionAnswers(lines)
		for i := range turns {
			for pi := range turns[i].Parts {
				p := &turns[i].Parts[pi]
				if p.Kind != "plan" || p.QID != second {
					continue
				}
				part = p
				if outcome, errored = p.Answer, p.Errored; outcome == "" {
					outcome, errored = answers[p.QID].Text, answers[p.QID].Errored
				}
			}
		}
		if outcome == "" {
			time.Sleep(time.Second)
		}
	}
	if part == nil {
		t.Fatalf("the plan never appeared in the transcript within %s (ExitPlanMode's record format "+
			"may have changed)\nsid=%s\nrecords mentioning ExitPlanMode:\n%s\npane:\n%s",
			planOutcomeWait, sid, planRecordDump(lines), tmuxx.CapturePane(tn))
	}
	if outcome == "" {
		t.Fatalf("the plan's outcome never appeared in the transcript within %s (approval went "+
			"through, yet the tool_result is not being read = the card stays undecided)\nsid=%s\npane:\n%s", planOutcomeWait, sid, tmuxx.CapturePane(tn))
	}
	// A chat button types nothing for a plan this call reads as answered (planCallState).
	if _, closed := claude.PlanCallState(sid, part.QID); !closed {
		t.Errorf("the plan was decided, yet its call %q reads as open: a chat button posted for it could decide the next plan", part.QID)
	}
	t.Logf("ExitPlanMode outcome (after planAnswerHead): %q", outcome)
	if v := claude.PlanVerdict(outcome, errored); v != claude.PlanApproved {
		t.Errorf("approved, yet the verdict is %q - with this wording the Console badge will not "+
			"read approved. Realign the vocabulary in planDecision.ts / plan_verdict.go with the "+
			"live text (this is the 2026-08-31 regression again):\n  %q",
			v, outcome)
	}
	// If the form that appends the plan body to the approval result (`## Approved Plan:`, from
	// 2.1.352 only for an edited plan, as `## Approved Plan (edited by user):`) switches to a
	// different marker, the body flows into the verdict and the badge goes wrong. Watch for it
	// by requiring no plan to remain after the head is cut off.
	if body := strings.TrimSpace(part.Plan); body != "" && strings.Contains(outcome, body) {
		t.Errorf("the outcome text still carries the whole plan body = the embedded marker changed. "+
			"Realign planAnswerHead / PLAN_BODY_MARKER with the live text:\n  %q", outcome)
	}
}

// A vanished pane is not proof of rejection: the transcript must resolve the
// original call before the test submits another prompt to the composer.
func requireLivePlanRejection(t *testing.T, tn, sid, id string, sentAt time.Time) {
	t.Helper()
	var last string
	for {
		frame := tmuxx.CapturePane(tn)
		up := planMenuUp(frame)
		pending := status.PendingPlanID(sid)
		lines := claude.TranscriptLines(sid)
		call := claude.PlanCall{ID: id}
		for _, ln := range lines {
			call.Add(ln)
		}
		result := claude.CollectInteractionAnswers(lines)[id]
		answer := result.Text
		snapshot := fmt.Sprintf("dialog=%t pending=%q latest=%q closed=%t outcome=%q", up, pending, call.Latest, call.Closed, answer)
		if snapshot != last {
			t.Logf("%s after chat rejection: %s", time.Since(sentAt), snapshot)
			last = snapshot
		}
		if pending != "" && pending != "call:"+id {
			t.Fatalf("another plan opened while rejecting %q: %s\npane:\n%s", id, snapshot, frame)
		}
		if !up && answer != "" {
			if verdict := claude.PlanVerdict(answer, result.Errored); verdict != claude.PlanRejected {
				t.Fatalf("the outcome for %q reads as %q after rejection: %q", id, verdict, answer)
			}
			if _, closed := claude.PlanCallState(sid, id); closed {
				return
			}
		}
		if time.Since(sentAt) >= planApproveWait {
			t.Fatalf("the chat rejection did not resolve the first dialog as rejected: %s\npane:\n%s", snapshot, frame)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// chooseDialogRow moves the ❯ marker onto the row containing want and only then presses
// Enter. Never blind-Enter a startup dialog: the highlighted row is whatever upstream
// decided this week, and on 2.1.248 that was "No, exit".
func chooseDialogRow(t *testing.T, tn, want string) {
	t.Helper()
	for i := 0; i < 5; i++ {
		cur := ""
		for _, ln := range strings.Split(tmuxx.CapturePane(tn), "\n") {
			if strings.Contains(ln, "❯") {
				cur = ln
				break
			}
		}
		if cur == "" {
			break
		}
		if strings.Contains(cur, want) {
			_ = tmuxx.Cmd("send-keys", "-t", tn, "Enter").Run()
			return
		}
		_ = tmuxx.Cmd("send-keys", "-t", tn, "Down").Run()
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("could not select the %q row in the startup dialog (the options may have changed shape)\npane:\n%s",
		want, tmuxx.CapturePane(tn))
}

func isYesLabel(s string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s)), "yes")
}

func hasYesRow(opts []planMenuOption) bool {
	for _, o := range opts {
		if isYesLabel(o.label) {
			return true
		}
	}
	return false
}

// planMenuUp reports whether the ExitPlanMode modal is still on screen. It asks for the pointer
// row (❯) as well as the options, because after approval the rendered history can still carry the
// option lines while nothing is selectable any more.
func planMenuUp(frame string) bool {
	opts := parseLivePlanMenu(frame)
	if len(opts) < 2 || !hasYesRow(opts) {
		return false
	}
	for _, o := range opts {
		if o.isDefault {
			return true
		}
	}
	return false
}

func waitPlanMenuGone(tn string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !planMenuUp(tmuxx.CapturePane(tn)) {
			return true
		}
		time.Sleep(time.Second)
	}
	return false
}

// planRecordDump lists the transcript records that mention ExitPlanMode. Without it a broken
// read path only says "the old shape is gone", which is the half of the answer that does not
// help - the new shape is the half that does. The prompt this test sends is synthetic (notes.txt
// containing "tmux"), so the records carry nothing worth withholding from the run log; they are
// cut to a readable size instead.
func planRecordDump(lines [][]byte) string {
	const (
		maxRecords = 5
		maxBytes   = 2000
	)
	var b strings.Builder
	n := 0
	for _, ln := range lines {
		if !bytes.Contains(ln, []byte("ExitPlanMode")) {
			continue
		}
		s := string(ln)
		if len(s) > maxBytes {
			s = strings.ToValidUTF8(s[:maxBytes], "") + "…(truncated)"
		}
		b.WriteString("  " + s + "\n")
		if n++; n >= maxRecords {
			b.WriteString("  …(further records omitted)\n")
			break
		}
	}
	if n == 0 {
		return "  (nothing mentions ExitPlanMode at all - the tool call itself never reached the transcript)"
	}
	return b.String()
}
