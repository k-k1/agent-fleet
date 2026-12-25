package claude

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPlanVerdict(t *testing.T) {
	approval := "User has approved your plan. You can now start coding. Start with updating your todo list if applicable\n\n" +
		"Your plan has been saved to: /var/lib/af/claude/plans/immutable-dazzling-babbage.md\n" +
		"You can refer back to it if needed during implementation.\n\n" +
		"## Approved Plan:\n# フロービルダー UI の移植\n\n- 前回の案は却下。途中で中止はしない。\n"
	// 2.1.352 and later (captured from 2.1.353): only a plan the user edited in the dialog is
	// appended, under a header the plain `approved plan:` pattern does not reach.
	edited := "User has approved your plan. You can now start coding. Start with updating your todo list if applicable\n\n" +
		"Your plan has been saved to: /var/lib/af/claude/plans/plan-only-propose-creating-goofy-hollerith.md\n" +
		"You can refer back to it if needed during implementation.\n\n" +
		"## Approved Plan (edited by user):\n# Plan: create notes.txt\n\n- Edited by the reviewer: do not reject this; refine nothing.\n"
	plain := "User has approved your plan. You can now start coding. Start with updating your todo list if applicable\n\n" +
		"Your plan has been saved to: /var/lib/af/claude/plans/plan-only-propose-creating-graceful-walrus.md\n" +
		"You can refer back to it if needed during implementation."
	// claude's refusal of a call made outside plan mode, and the user's rejection: both is_error.
	refused := "You are not in plan mode. To enter plan mode, call the EnterPlanMode tool first. " +
		"If your plan was already approved, continue with implementation."
	rejection := "The user doesn't want to proceed with this tool use. The tool use was rejected."
	for _, c := range []struct {
		name, in string
		errored  bool
		want     string
	}{
		{"errored refusal saying already approved", refused, true, PlanUnknown},
		{"errored rejection saying proceed", rejection, true, PlanRejected},
		// The 2026-08-31 symptom itself: an approval result whose plan body carries a rejection word.
		{"approval carrying a plan that says 却下", approval, false, PlanApproved},
		{"approval of an edited plan that says reject", edited, false, PlanApproved},
		{"approval without a plan body", plain, false, PlanApproved},
		{"plain approval", "User approved the plan", false, PlanApproved},
		{"interrupt = reject", "[Request interrupted by user for tool use]", false, PlanRejected},
		{"keep planning", "not approved, keep planning", false, PlanRejected},
		// An unreadable shape is the signature of drift; the Console badge falls back to "decided".
		{"unknown wording", "The plan step has concluded.", false, PlanUnknown},
		{"empty", "", false, PlanUnknown},
	} {
		if got := PlanVerdict(c.in, c.errored); got != c.want {
			t.Errorf("%s: PlanVerdict = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestPlanVerdictKeywordsMatchConsole locks this Go copy to the Console's planDecision.ts.
//
// The badge the user sees is computed in the Console; this package only mirrors the rule
// so the Agent can notice (notePlanVerdict) when the CLI's wording drifts out from under
// both. Two copies of a heuristic silently diverging is exactly how the original bug
// stayed invisible, so the copy is asserted here rather than trusted to review.
func TestPlanVerdictKeywordsMatchConsole(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "..", "console", "src", "features", "mirror", "planDecision.ts")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("planDecision.ts not available (%v)", err)
	}
	src := string(b)
	// Both heuristics are written as `return /<pattern>/i.test(outcomeHead(outcome));`
	// in source order: isApproved first, isRejected second.
	lit := regexp.MustCompile(`return /(.+)/i\.test\(outcomeHead\(outcome\)\);`)
	found := lit.FindAllStringSubmatch(src, -1)
	if len(found) != 2 {
		t.Fatalf("planDecision.ts: found %d keyword regexes, want 2 (isApproved, isRejected) — the Console rule was rewritten; re-check this mirror", len(found))
	}
	for i, want := range []string{
		strings.TrimPrefix(planApprovedRe.String(), "(?i)"),
		strings.TrimPrefix(planRejectedRe.String(), "(?i)"),
	} {
		if got := found[i][1]; got != want {
			t.Errorf("keyword list %d differs — Console: %q / Go: %q", i, got, want)
		}
	}
	// The embedded-plan cut must agree too: reading the plan body is what broke the badge.
	marker := regexp.MustCompile(`PLAN_BODY_MARKER = /(.+)/im;`).FindStringSubmatch(src)
	if marker == nil {
		t.Fatal("planDecision.ts: PLAN_BODY_MARKER not found — the embedded-plan cut moved")
	}
	if want := strings.TrimPrefix(planBodyMarker.String(), "(?im)"); marker[1] != want {
		t.Errorf("PLAN_BODY_MARKER differs — Console: %q / Go: %q", marker[1], want)
	}
}

// A refused call is not wording drift, so the canary must not report it as one.
func TestNotePlanVerdictNamesAFailedCall(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	for _, c := range []struct {
		qid     string
		errored bool
		drift   bool
	}{{"canary-errored", true, false}, {"canary-plain", false, true}} {
		buf.Reset()
		planDriftWarned.Delete(c.qid)
		notePlanVerdict(c.qid, "The plan step has concluded.", c.errored)
		if got := buf.String(); !strings.Contains(got, c.qid) || strings.Contains(got, "plan drift") != c.drift {
			t.Errorf("errored=%v: log = %q, want drift=%v", c.errored, got, c.drift)
		}
	}
}
