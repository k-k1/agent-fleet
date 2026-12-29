// The options of a session's question as buttons (ADR 0159 decision 2). A press sends the question as
// it stood here with the option's place and label, and the Agent gives the answer only if that very
// asking still waits. Everything is the session's own text and is drawn as plain text.
import { useId } from "react";
import { create } from "zustand";
import { Button } from "../../ui/Button.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { tMaybe, useT } from "../../lib/i18n/index.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { isTransientErr } from "../../core/api/client.ts";
import { assistantAnswer } from "./api.ts";
import type { Fact, Given, MainView, Question } from "./api.ts";
import { factTitle } from "./facts.ts";

export const questionFor = (f: Fact, view: MainView): Question | undefined =>
  view.questions?.find((q) => q.key === f.key && q.version === f.version);

const givenFor = (f: Fact, view: MainView): Given | undefined => view.given?.find((g) => g.key === f.key && g.version === f.version);

/** What this page knows of a press before the Agent's record tells, shared by all places that show
 *  the same question. */
type Pressed = { busy?: boolean; label?: string; state?: string };
export const useAnswered = create<Record<string, Pressed>>(() => ({}));

export function Answer({ f, view, reload }: { f: Fact; view: MainView; reload(): Promise<boolean> }) {
  const tr = useT();
  const toast = useToast();
  const id = useId();
  const at = [getFoldScopeRev(), f.key, f.version].join("\n");
  const mine = useAnswered((s) => s[at]);
  const put = (p: Pressed) => useAnswered.setState({ [at]: p });
  const given = givenFor(f, view) ?? (mine?.state ? mine : undefined);
  if (given) {
    return (
      <p className={given.state === "sent" ? "asstmain-faint" : "asstmain-warn"} role="status">
        {tr(given.state === "sent" ? "asst.main.answer.sent" : "asst.main.answer.unknown", { label: given.label ?? "" })}
      </p>
    );
  }
  const q = questionFor(f, view);
  if (!q) return null;

  const answer = async (choice: number) => {
    if (useAnswered.getState()[at]?.busy) return; // the buttons stay focusable meanwhile
    put({ busy: true });
    const label = q.ask.choices[choice].label;
    const r = await assistantAnswer(q, choice).catch(() => null);
    let next: Pressed = {};
    if (r && !("error" in r) && r.state) next = { label, state: r.state };
    else {
      const e = r && "error" in r && !isTransientErr(r) ? r.error : undefined;
      toast(!e ? tr("asst.main.answer.no_answer") : (tMaybe(`err.${e.code}`) ?? tr("asst.main.answer.failed", { why: e.message || e.code || "" })), { kind: "error" });
    }
    // Pressing again is safe whatever became of it: the Agent sends one answer for an asking.
    put({ ...next, busy: true });
    await reload();
    put(next);
  };
  return (
    <section className="asstmain-start" aria-labelledby={id}>
      <h4 id={id}>{q.ask.header || tr("asst.main.answer.head")}</h4>
      <p className="asstmain-prompt" id={`${id}-q`}>
        {q.ask.question}
      </p>
      <ul className="asstmain-choices">
        {q.ask.choices.map((c, i) => (
          <li key={i}>
            <Button small aria-disabled={mine?.busy || undefined} aria-label={`${tr("asst.main.answer.do", { label: c.label })}: ${factTitle(f)}`} aria-describedby={c.description ? `${id}-q ${id}-${i}` : `${id}-q`} onClick={() => void answer(i)}>
              {c.label}
            </Button>
            {c.description && <span id={`${id}-${i}`}>{c.description}</span>}
          </li>
        ))}
      </ul>
      <p className="asstmain-faint" role="status">{tr(mine?.busy ? "asst.main.answer.busy" : "asst.main.answer.hint")}</p>
    </section>
  );
}
