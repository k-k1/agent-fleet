// What the main conversation says about a fact, in fixed wording and without a model.
import { t, tMaybe } from "../../lib/i18n/index.ts";
import { kindLabel } from "../../lib/sessionkind.ts";
import type { Fact, Gap, MainView, Source } from "./api.ts";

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

/** What became of a fact of an earlier message.
 *  "gone" only where its source was read and names no gap for it: silence is not an end. */
export type FactState = { is: "same" | "changed"; fact: Fact } | { is: "gone" | "unknown" };

export function factState(f: Fact, view: Pick<MainView, "facts" | "sources">): FactState {
  const now = view.facts.find((x) => x.key === f.key);
  if (now) return { is: now.version === f.version ? "same" : "changed", fact: now };
  const name = f.kind === "sign_in" ? SIGN_IN_SOURCES[f.provider ?? ""] : SOURCES[f.kind];
  const src = view.sources.find((s) => s.name === name);
  if (!src?.read || src.gaps?.some((g) => g.key === f.key || openQueryGap(f, g))) return { is: "unknown" };
  return { is: "gone" };
}

/** A saved query that was not read in full says nothing about an item it no longer lists. */
const openQueryGap = (f: Fact, g: Gap): boolean => f.kind === "work_item" && !!g.key?.startsWith("query:");

/** The sources that did not tell everything. */
export const gapSources = (sources: Source[]): Source[] => sources.filter((s) => !s.read || !!s.gaps?.length);

export const gapWhy = (g: Gap): string => tMaybe(`asst.main.gap.${g.reason}`) ?? g.reason;
