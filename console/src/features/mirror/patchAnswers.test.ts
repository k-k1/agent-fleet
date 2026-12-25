import { describe, expect, it } from "vitest";
import { pageAnswers, patchAnswers } from "./interactionAnswers.ts";

describe("patchAnswers", () => {
  it("replaces a stale plan result with the authoritative answer for its tool-use id", () => {
    const turns = [{
      role: "assistant",
      text: "",
      parts: [{
        kind: "plan",
        qid: "plan-approved",
        plan: "# Same plan",
        answer: "The tool use was rejected",
      }],
      inTok: 0,
      outTok: 0,
      cacheRead: 0,
      cacheCreate: 0,
    }];

    const patched = patchAnswers(turns, {
      "plan-approved": { text: "User has approved your plan. You can now start coding." },
    });

    expect(patched[0].parts?.[0].answer).toContain("approved");
  });

  it("keeps the same array when the authoritative answer is already applied", () => {
    const answer = "User has approved your plan.";
    const turns = [{
      role: "assistant",
      text: "",
      parts: [{ kind: "plan", qid: "plan-approved", plan: "# Same plan", answer }],
      inTok: 0,
      outTok: 0,
      cacheRead: 0,
      cacheCreate: 0,
    }];

    expect(patchAnswers(turns, { "plan-approved": { text: answer } })).toBe(turns);
  });

  it("marks a question turn declined and does not touch the plan reconciliation path", () => {
    const turns = [
      {
        role: "assistant",
        text: "",
        parts: [{ kind: "question", qid: "q1", questions: [], answer: "", declined: false }],
        inTok: 0,
        outTok: 0,
        cacheRead: 0,
        cacheCreate: 0,
      },
    ];

    const patched = patchAnswers(turns, {
      q1: { text: "The user doesn't want to proceed…", declined: true },
    });

    expect(patched[0].parts?.[0].answer).toBe("The user doesn't want to proceed…");
    expect(patched[0].parts?.[0].declined).toBe(true);
  });

  it("keeps the same array when the declined flag is already applied", () => {
    const turns = [
      {
        role: "assistant",
        text: "",
        parts: [{ kind: "question", qid: "q1", questions: [], answer: "declined text", declined: true }],
        inTok: 0,
        outTok: 0,
        cacheRead: 0,
        cacheCreate: 0,
      },
    ];

    expect(patchAnswers(turns, { q1: { text: "declined text", declined: true } })).toBe(turns);
  });

  it("replaces the text of a plan the user edited, once", () => {
    const answer = "User has approved your plan.";
    const turns = [{ parts: [{ kind: "plan", qid: "p1", plan: "# Presented", answer }] }];
    const answers = { p1: { text: answer, editedPlan: "# Edited" } };

    const patched = patchAnswers(turns, answers);

    expect(patched[0].parts[0].plan).toBe("# Edited");
    expect(patchAnswers(patched, answers)).toBe(patched);
  });

  it("leaves a card alone for an empty text, which only says the dialog is closed", () => {
    const turns = [{ parts: [{ kind: "plan", qid: "p1", plan: "# Plan" }] }];

    expect(patchAnswers(turns, { p1: { text: "" } })).toBe(turns);
  });
});

describe("pageAnswers", () => {
  it("lays the held map over the page's own", () => {
    expect(pageAnswers({ a: { text: "page" }, b: { text: "page" } }, { b: { text: "held" } })).toEqual({
      a: { text: "page" },
      b: { text: "held" },
    });
    expect(pageAnswers(undefined, null)).toEqual({});
  });
});

describe("patchAnswers: an errored plan result", () => {
  it("carries errored onto the plan part, even when the text is already there", () => {
    const answer = "If your plan was already approved, continue with implementation.";
    const turns = [{ parts: [{ kind: "plan", qid: "p1", answer, errored: undefined as boolean | undefined }] }];
    const patched = patchAnswers(turns, { p1: { text: answer, errored: true } });
    expect(patched[0].parts[0]).toMatchObject({ errored: true });
    expect(patchAnswers(patched, { p1: { text: answer, errored: true } })).toBe(patched);
  });
});
