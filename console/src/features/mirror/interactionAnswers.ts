type AnswerPart = {
  kind?: string;
  qid?: string;
  answer?: string;
  declined?: boolean;
  errored?: boolean;
  plan?: string;
  output?: string;
  status?: string;
};

type AnswerTurn = {
  parts?: AnswerPart[];
};

// One interaction tool's resolved tool_result, as the Agent sends it (claude.
// InteractionAnswer): the text, plus whether it was a decline (an Escape out of the
// AskUserQuestion modal) rather than a genuine answer. declined is only meaningful for
// kind=question — ExitPlanMode/delegation entries never set it. errored is the is_error of an
// ExitPlanMode result, set for kind=plan alone. editedPlan is the body of a plan
// the user edited in the dialog, for a card that may still hold the text it was presented with.
export type InteractionAnswerWire = { text: string; declined?: boolean; errored?: boolean; editedPlan?: string };

// The map for a page of older turns: the page's own was taken when the Agent served it, and a poll
// carrying a later verdict can be applied before the page arrives. Neither aggSame nor an unchanged
// response sends that verdict again, so the newest map held is laid over the page's.
export function pageAnswers(
  page: Record<string, InteractionAnswerWire> | null | undefined,
  held: Record<string, InteractionAnswerWire> | null | undefined,
): Record<string, InteractionAnswerWire> {
  return { ...page, ...held };
}

// Reconcile the whole-transcript interaction map onto turns already held by the
// Console. The map is authoritative, so it also repairs a stale window-local answer.
export function patchAnswers<T extends AnswerTurn>(
  turns: T[],
  answers: Record<string, InteractionAnswerWire> | null | undefined,
): T[] {
  if (!answers) return turns;
  let changed = false;
  const next = turns.map((t) => {
    if (!t.parts) return t;
    let pchanged = false;
    const parts = t.parts.map((p) => {
      const a = p.qid ? answers[p.qid] : undefined;
      if (!a || !a.text) return p;
      if (p.kind === "question" && (p.answer !== a.text || !!p.declined !== !!a.declined)) {
        pchanged = true;
        return { ...p, answer: a.text, declined: a.declined };
      }
      if (p.kind === "plan") {
        const plan = a.editedPlan || p.plan;
        if (p.answer === a.text && plan === p.plan && !!p.errored === !!a.errored) return p;
        pchanged = true;
        return { ...p, answer: a.text, errored: a.errored, plan };
      }
      if (p.kind === "delegation" && p.status !== "completed") {
        pchanged = true;
        return { ...p, output: a.text, status: "completed" };
      }
      return p;
    });
    if (!pchanged) return t;
    changed = true;
    return { ...t, parts };
  });
  return changed ? next : turns;
}
