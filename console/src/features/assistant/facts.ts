// What the main conversation says about a fact, in fixed wording and without a model.
import { t, tMaybe } from "../../lib/i18n/index.ts";
import { kindLabel } from "../../lib/sessionkind.ts";
import type { Fact, Gap, Hidden, MainView, Said, Source } from "./api.ts";

/** The groups of "To do", what waits for an answer first. A kind this Console does not know comes last. */
const KINDS = ["session", "sign_in", "queue", "schedule", "pull_request", "working_copy", "work_item"];

export const KIND_ICONS: Record<string, string> = {
  session: "comment-discussion",
  sign_in: "key",
  queue: "list-ordered",
  schedule: "calendar",
  pull_request: "git-pull-request",
  working_copy: "repo",
  work_item: "issues",
};

/** The facts by kind. Within a kind they keep the order they came in. */
export function groupFacts(facts: Fact[]): { kind: string; facts: Fact[] }[] {
  const by = new Map<string, Fact[]>();
  for (const f of facts) by.set(f.kind, [...(by.get(f.kind) ?? []), f]);
  const place = (k: string) => (KINDS.includes(k) ? KINDS.indexOf(k) : KINDS.length);
  return [...by].map(([kind, list]) => ({ kind, facts: list })).sort((a, b) => place(a.kind) - place(b.kind));
}

/** A work item that waits for nobody: merely open, with no session of the member's. */
export const isBacklog = (f: Fact): boolean => f.kind === "work_item" && !f.started?.length && f.reasons.length === 1 && f.reasons[0] === "open";

/** How many things of the facts wait: none of the backlog, and the working copies as one. The Agent
 *  counts by the same rule (assistmain/todo.go); its testdata/todo_count.json holds both to it. */
export function counted(facts: Fact[]): number {
  const waiting = facts.filter((f) => !isBacklog(f));
  const copies = waiting.filter((f) => f.kind === "working_copy").length;
  return waiting.length - Math.max(0, copies - 1);
}

export const kindName = (kind: string): string => tMaybe(`asst.main.kind.${kind}`) ?? kind;
export const sourceName = (name: string): string => tMaybe(`asst.main.source.${name}`) ?? name;

/** What the fact is about. */
export function factTitle(f: Fact): string {
  switch (f.kind) {
    case "sign_in":
      return f.provider === "agent" ? kindLabel(f.item) : f.title || f.item || "";
    case "pull_request":
    case "work_item":
      return [f.item, f.title].filter(Boolean).join(" ");
    case "working_copy":
      return [f.folder, f.branch && `(${f.branch})`].filter(Boolean).join(" ");
    case "schedule":
    case "queue":
      return f.title || kindName(f.kind);
    default:
      return f.title || f.item || f.key;
  }
}

/** Why it is told. */
export const factWhy = (f: Fact): string =>
  f.reasons.map((r) => tMaybe(`asst.main.why.${f.kind}.${r}`) ?? r).join(t("asst.main.join"));

const SIGN_IN_SOURCES: Record<string, string> = { agent: "agent_sign_ins", mcp: "mcp_sign_ins", aws: "cloud_sign_ins", gcp: "cloud_sign_ins" };
const SOURCES: Record<string, string> = {
  session: "sessions",
  working_copy: "working_copies",
  pull_request: "pull_requests",
  schedule: "schedules",
  queue: "queues",
  work_item: "work_items",
};

const sourceOf = (f: Fact): string | undefined => (f.kind === "sign_in" ? SIGN_IN_SOURCES[f.provider ?? ""] : SOURCES[f.kind]);

type Sight = Pick<MainView, "hidden" | "voice">;
export const isOff = (source: string | undefined, view: Sight): boolean => !!view.voice?.sources?.some((s) => s.off && s.name === source);

/** Whether what a model wrote was made from something that is off now. The Agent refuses a first prompt
 *  with such text (Voice.lapsed). */
export const lapsed = (said: Said, view: Sight): boolean =>
  said.from
    ? said.from.some((s) => isOff(s, view) || (s === "extracts" && view.voice?.extracts === false))
    : view.voice?.extracts === false || !!view.voice?.sources?.some((s) => s.off);

/** Why the member does not want to see it now: its source is "off", or what they pressed. */
export function outOfSight(f: Fact, view: Sight): "off" | Hidden | undefined {
  return isOff(sourceOf(f), view) ? "off" : view.hidden?.find((h) => h.key === f.key && h.version === f.version);
}

/** What became of a fact of an earlier message. `now` false: the present fact is itself the newest
 *  observation there is and not the present state; `gaps` are what is not known about it.
 *  "gone" only where its source was read and names no gap for it: silence is not an end. */
export type FactState = { is: "same" | "changed"; fact: Fact; now: boolean; gaps: Gap[] } | { is: "gone" | "unknown" };

export function factState(f: Fact, view: Pick<MainView, "facts" | "sources">): FactState {
  const fact = view.facts.find((x) => x.key === f.key);
  if (fact) {
    const gaps = view.sources.flatMap((s) => s.gaps ?? []).filter((g) => g.key === f.key);
    return { is: fact.version === f.version ? "same" : "changed", fact, now: fact.seen !== "last", gaps };
  }
  const name = sourceOf(f);
  const src = view.sources.find((s) => s.name === name);
  if (!src?.read || src.gaps?.some((g) => g.key === f.key || openQueryGap(f, g))) return { is: "unknown" };
  return { is: "gone" };
}

/** A saved query that was not read in full says nothing about an item it no longer lists. */
const openQueryGap = (f: Fact, g: Gap): boolean => f.kind === "work_item" && !!g.key?.startsWith("query:");

/** The sources that did not tell everything. */
export const gapSources = (view: MainView): Source[] => view.sources.filter((s) => (!s.read || !!s.gaps?.length) && !isOff(s.name, view));

export const gapWhy = (reasons: string[]): string =>
  [...new Set(reasons)].map((r) => tMaybe(`asst.main.gap.${r}`) ?? r).join(t("asst.main.join"));
