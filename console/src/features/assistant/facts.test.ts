import { afterEach, describe, expect, it } from "vitest";
import { readFileSync } from "node:fs";
import { setLocale, tMaybe } from "../../lib/i18n/index.ts";
import { assistant as en } from "../../lib/i18n/locales/en/assistant.ts";
import { assistant as ja } from "../../lib/i18n/locales/ja/assistant.ts";
import type { Fact, Source } from "./api.ts";
import { counted, factState, factTitle, factWhy, gapSources, groupFacts } from "./facts.ts";

const fact = (over: Partial<Fact>): Fact => ({
  key: "k", version: "1", kind: "session", reasons: ["question"], since: "2026-12-27T00:00:00Z", observedAt: "2026-12-27T00:00:00Z", seen: "now", ...over,
});
const source = (name: string, over: Partial<Source> = {}): Source => ({ name, read: true, observedAt: "", ...over });

afterEach(() => setLocale("ja"));

// The Agent finds what a model added by this place in the prompt (assistmain, madeFrom).
it("ends a first prompt with the advice, on a line of its own", () => {
  for (const c of [en, ja]) expect(c["asst.main.start.advice"]).toMatch(/\n\{advice\}$/);
});

describe("the wording of facts", () => {
  it("has words for every reason, source and gap the two collectors tell", () => {
    const read = (p: string) => readFileSync(new URL("../../../../" + p, import.meta.url), "utf8");
    const agent = read("workspace/agent/internal/assistfacts/assistfacts.go");
    const cp = read("control-plane/internal/assistfacts/assistfacts.go");
    const values = (src: string, prefix: string) => [...src.matchAll(new RegExp(`\\b${prefix}\\w+\\s*=\\s*"(\\w+)"`, "g"))].map((m) => m[1]);
    const why: Record<string, string[]> = {
      session: ["question", "plan", "permission", "blocked", "spend_limit", "turn_failed"],
      sign_in: ["sign_in_again", "needs_permission"],
      pull_request: ["checks_failed", "conflict", "changes_requested", "ready"],
      working_copy: ["uncommitted", "no_remote", "unpushed"],
      schedule: ["approval", "failed", "skipped"],
      queue: ["paused", "held", "unconfirmed", "tenant_off", "no_report", "no_references", "no_tidy"],
      work_item: ["open", "in_progress", "other"],
    };
    const kinds = [...values(agent, "Kind"), ...values(cp, "Kind")];
    const sources = [...values(agent, "Source"), ...values(cp, "Source")];
    const gaps = [...values(agent, "Gap"), ...values(cp, "Gap")];
    expect(kinds.sort()).toEqual(Object.keys(why).sort());
    expect(sources).toHaveLength(9);
    expect(gaps.length).toBeGreaterThan(6);
    const keys = [
      ...kinds.map((k) => `asst.main.kind.${k}`),
      ...sources.map((s) => `asst.main.source.${s}`),
      ...gaps.map((g) => `asst.main.gap.${g}`),
      ...Object.entries(why).flatMap(([k, rs]) => rs.map((r) => `asst.main.why.${k}.${r}`)),
    ];
    for (const l of ["ja", "en"] as const) {
      setLocale(l);
      expect(keys.filter((k) => !tMaybe(k))).toEqual([]);
    }
  });

  it("names the subject and falls back on what it was given", () => {
    setLocale("en");
    expect(factTitle(fact({ kind: "pull_request", item: "acme/web#7", title: "Fix" }))).toBe("acme/web#7 Fix");
    expect(factTitle(fact({ kind: "working_copy", folder: "web", branch: "main" }))).toBe("web (main)");
    expect(factTitle(fact({ kind: "queue", title: "" }))).toBe("Message queues");
    expect(factWhy(fact({ kind: "pull_request", reasons: ["conflict", "brand_new"] }))).toBe("Has a conflict, brand_new");
  });

  it("groups by kind, with an unknown kind last", () => {
    const g = groupFacts([fact({ kind: "later", key: "z" }), fact({ kind: "work_item", key: "b" }), fact({ key: "a" }), fact({ key: "c" })]);
    expect(g.map((x) => [x.kind, x.facts.map((f) => f.key).join()])).toEqual([["session", "a,c"], ["work_item", "b"], ["later", "z"]]);
  });
});

describe("what became of a fact", () => {
  const f = fact({ key: "session:s1" });
  const is = (over: Partial<Fact>, facts: Fact[], sources: Source[]) => factState(fact({ key: "session:s1", ...over }), { facts, sources }).is;
  it("tells the same occurrence from a new one", () => {
    expect(is({}, [f], [])).toBe("same");
    expect(is({}, [{ ...f, version: "2" }], [])).toBe("changed");
  });
  it("calls it gone only where its source was read whole", () => {
    expect(is({}, [], [source("sessions")])).toBe("gone");
    expect(is({}, [], [source("sessions", { gaps: [{ key: "session:other", reason: "unreadable" }] })])).toBe("gone");
    expect(is({}, [], [source("sessions", { read: false })])).toBe("unknown");
    expect(is({}, [], [source("sessions", { gaps: [{ key: "session:s1", reason: "busy" }] })])).toBe("unknown");
    expect(is({}, [], [])).toBe("unknown");
    expect(is({ kind: "sign_in", provider: "mcp" }, [], [source("mcp_sign_ins")])).toBe("gone");
    expect(is({ kind: "work_item" }, [], [source("work_items", { gaps: [{ key: "query:q", reason: "partial" }] })])).toBe("unknown");
    expect(is({ kind: "brand_new" }, [], [source("sessions")])).toBe("unknown");
  });
  it("lists the sources that did not tell everything", () => {
    const sources = [source("a"), source("b", { read: false }), source("c", { gaps: [{ reason: "stale" }] })];
    const view = { workspace: "read", collectedAt: "", facts: [], sources };
    expect(gapSources(view).map((s) => s.name)).toEqual(["b", "c"]);
    const voice = { seen: true, off: false, extracts: true, sources: [{ name: "b", off: true }, { name: "c", off: false }] };
    expect(gapSources({ ...view, voice }).map((s) => s.name)).toEqual(["c"]);
  });
});

// The Agent's table: "ほか N 件" is counted there and the tab's number here.
it("counts what waits as the Agent does", () => {
  type Row = { kind: string; reasons: string[]; started?: boolean; times?: number };
  const table = JSON.parse(readFileSync(new URL("../../../../workspace/agent/internal/assistmain/testdata/todo_count.json", import.meta.url), "utf8")) as { name: string; count: number; facts: Row[] }[];
  expect(table.length).toBeGreaterThan(0);
  for (const c of table) {
    const facts = c.facts.flatMap((r) =>
      Array.from({ length: r.times ?? 1 }, (_, i) => fact({ key: `${r.kind}${i}`, kind: r.kind, reasons: r.reasons, started: r.started ? [{ session: "x" }] : undefined })),
    );
    expect(counted(facts), c.name).toBe(c.count);
  }
});
