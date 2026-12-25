import { describe, it, expect } from "vitest";
import { isApproved, isRejected, outcomeHead, planOutcome } from "./planDecision.ts";

// A real approval tool_result from the current CLI (captured from a live transcript):
// header, saved-plan path, then the WHOLE plan Markdown under "## Approved Plan:".
const approvalWith = (plan: string) =>
  "User has approved your plan. You can now start coding. Start with updating your todo list if applicable\n\n" +
  "Your plan has been saved to: /var/lib/af/claude/plans/immutable-dazzling-babbage.md\n" +
  "You can refer back to it if needed during implementation.\n\n" +
  "## Approved Plan:\n" +
  plan;

// Regression guard: clicking reject on a plan actually APPROVED it, while the card stayed badged
// Reject (optimistic). Two separate defects, both covered here:
//   1. reject drove claude's ExitPlanMode menu by a fixed keystroke offset (Down×3),
//      which wraps onto a "Yes" row on shorter CLI menus. Reject is now interrupt-based;
//      approve is the layout-independent "Enter = accept the highlighted default".
//   2. the badge never reconciled the optimistic reject mark against the real outcome.

describe("isApproved / isRejected", () => {
  it("classifies real ExitPlanMode outcome texts", () => {
    expect(isApproved("User approved the plan")).toBe(true);
    expect(isApproved("承認しました。実行します")).toBe(true);
    // An interrupt is how a reject/Escape is recorded — must NOT read as approval.
    expect(isApproved("[Request interrupted by user for tool use]")).toBe(false);
    expect(isRejected("[Request interrupted by user for tool use]")).toBe(true);
    expect(isRejected("Keep planning")).toBe(true);
    expect(isRejected("却下")).toBe(true);
  });

  // Regression guard: the CLI embeds the approved plan in the tool_result, so a keyword match
  // over the whole text reads the PLAN's prose instead of the verdict.
  it("ignores the approved plan the CLI embeds in the result", () => {
    const plan =
      "# フロービルダー UI の移植\n\n## 非目標\n- 既存 API の作り直しはしない（前回の案は却下）。\n" +
      "- 途中で中止せず、モックのまま出す案は refine せず reject する。\n";
    expect(outcomeHead(approvalWith(plan))).not.toContain("却下");
    expect(isApproved(approvalWith(plan))).toBe(true);
    expect(isRejected(approvalWith(plan))).toBe(false);
    // …and the badge that the user actually sees.
    expect(planOutcome(approvalWith(plan), false)).toBe("approved");
    expect(planOutcome(approvalWith(plan), true)).toBe("approved");
  });

  // 2.1.352 and later (captured from 2.1.353) append the plan only when the user edited it, under
  // a header with "(edited by user)" between "Approved Plan" and the colon.
  it("ignores an edited plan the CLI embeds in the result", () => {
    const edited =
      "User has approved your plan. You can now start coding. Start with updating your todo list if applicable\n\n" +
      "Your plan has been saved to: /var/lib/af/claude/plans/p.md\n" +
      "You can refer back to it if needed during implementation.\n\n" +
      "## Approved Plan (edited by user):\n# Plan\n\n- Edited by the reviewer: do not reject this; refine nothing.\n";
    expect(outcomeHead(edited)).not.toContain("Edited by the reviewer");
    expect(isRejected(edited)).toBe(false);
    expect(planOutcome(edited, false)).toBe("approved");
  });

  it("still reads a rejection whose feedback mentions approval words", () => {
    // The reject side carries the user's feedback; the verdict is the header, as always.
    expect(planOutcome("[Request interrupted by user for tool use]\nyes, but split it first", false)).toBe("rejected");
  });
});

describe("planOutcome reconciliation", () => {
  it("shows Reject optimistically before the outcome lands", () => {
    // User just clicked reject; the tool_result is a poll or two behind.
    expect(planOutcome(undefined, true)).toBe("rejected");
    expect(planOutcome("", true)).toBe("rejected");
  });

  it("keeps Reject once the real interrupt result lands", () => {
    expect(planOutcome("[Request interrupted by user for tool use]", true)).toBe("rejected");
  });

  it("a definitive approval overrides a stale optimistic Reject (the reported symptom)", () => {
    // The exact screenshot case: optimistic reject flag set, but the transcript says the
    // plan was approved. The badge must correct itself to Approved, not lie as Reject.
    expect(planOutcome("User approved the plan and started coding", true)).toBe("approved");
  });

  it("badges an approval as approved and a rejection as rejected without the optimistic flag", () => {
    expect(planOutcome("proceed", false)).toBe("approved");
    expect(planOutcome("not approved, keep planning", false)).toBe("rejected");
  });

  it("never reads an errored result as approved", () => {
    // claude's refusal of a call made outside plan mode: "already approved" matched `approv`.
    const refused =
      "You are not in plan mode. To enter plan mode, call the EnterPlanMode tool first. " +
      "If your plan was already approved, continue with implementation.";
    expect(planOutcome(refused, false, true)).toBe("decided");
    // The user's rejection is errored too and still reads as rejected, "proceed" notwithstanding.
    const rejection = "The user doesn't want to proceed with this tool use. The tool use was rejected.";
    expect(planOutcome(rejection, false, true)).toBe("rejected");
    // The optimistic mark is keyed by plan text: rejecting a later proposal of the same plan
    // marks this refused call too, and it was never rejected.
    expect(planOutcome(refused, true, true)).toBe("decided");
  });

  it("stays neutral (decided) when the outcome is unknown and nothing was optimistically rejected", () => {
    expect(planOutcome("", false)).toBe("decided");
    expect(planOutcome(undefined, false)).toBe("decided");
  });
});
