// Two tabs or devices over one server copy (ADR 0160 decision 3), against an Agent that compares and
// stores (test/prefsServer.ts). What must hold: a change to another setting is never undone, one to
// the same setting is never overwritten unseen, and nothing the Console does not know is dropped.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakePrefsAgent } from "../test/prefsServer.ts";

const link = vi.hoisted(() => ({ agent: null as any }));
vi.mock("../core/api/client.ts", () => ({
  api: (p: string) => link.agent.api(p),
  apiJSON: (p: string, m: string, b: unknown) => link.agent.apiJSON(p, m, b),
}));

let agent: FakePrefsAgent;
const start = (stored: Record<string, unknown> = {}) => (link.agent = agent = new FakePrefsAgent(stored));

type Tab = typeof import("./settings.ts") & { told: string[][] };

/** A tab that has read the server copy. Its module, and so its state, is its own. */
async function openTab(local: Record<string, unknown> = {}): Promise<Tab> {
  localStorage.clear();
  localStorage.setItem("af-display-settings", JSON.stringify(local));
  vi.resetModules();
  const s = await import("./settings.ts");
  const told: string[][] = [];
  s.subscribePrefsConflict((keys) => told.push(keys));
  await s.hydrateUIPrefs();
  return Object.assign(Object.create(s), { told }) as Tab;
}

const settle = () => vi.advanceTimersByTimeAsync(1_000);

beforeEach(() => {
  vi.useFakeTimers();
  start();
});
afterEach(() => vi.useRealTimers());

const row = (model: string) => ({ model, effort: "", startMode: "normal", skipPermissions: true });

describe("two tabs over one server copy", { timeout: 60_000 }, () => {
  it("sends what changed and nothing else", async () => {
    start({ chatSize: 15, iconSet: "vscode" });
    const a = await openTab();
    a.setSetting("chatSize", 16);
    await settle(); // the first save also stores the defaults that were missing
    a.setSetting("chatSize", 17);
    await settle();
    expect(agent.edits()[1]).toEqual([{ path: ["chatSize"], was: 16, now: 17 }]);
    a.setSetting("chatSize", 17);
    await settle();
    expect(agent.edits()).toHaveLength(2);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("keeps both of two different settings", async () => {
    start({ chatSize: 15, iconSet: "vscode" });
    const a = await openTab();
    const b = await openTab();
    a.setSetting("chatSize", 17);
    await settle();
    b.setSetting("iconSet", "seti");
    await settle();
    expect(agent.stored).toMatchObject({ chatSize: 17, iconSet: "seti" });
    expect([a.told, b.told]).toEqual([[], []]);
  });

  it("keeps the defaults of two agents inside one key, and what a row holds besides", async () => {
    const route = { route: "anthropic-api", connection: "X" };
    start({ agentLaunchDefaults: { claude: { ...row("opus"), route }, codex: row("") } });
    const a = await openTab();
    const b = await openTab();
    const edit = (s: Tab, kind: string, model: string) => {
      const cur = s.getSettings().agentLaunchDefaults;
      s.setSetting("agentLaunchDefaults", { ...cur, [kind]: { ...cur[kind], model } });
    };
    edit(a, "claude", "sonnet");
    await settle();
    edit(b, "codex", "gpt-x");
    await settle();
    const rows = agent.stored.agentLaunchDefaults as Record<string, any>;
    expect(rows.claude).toEqual({ ...row("sonnet"), route });
    expect(rows.codex.model).toBe("gpt-x");
    expect(b.told).toEqual([]);
  });

  it("keeps both of two entries added to a map that was not there", async () => {
    const a = await openTab();
    const b = await openTab();
    a.setSetting("keybindings", { "app.palette": "Ctrl+P" });
    await settle();
    b.setSetting("keybindings", { "app.settings": "Ctrl+," });
    await settle();
    expect(agent.stored.keybindings).toEqual({ "app.palette": "Ctrl+P", "app.settings": "Ctrl+," });
    b.setSetting("keybindings", { "app.settings": "Ctrl+," }); // takes the other one away, having seen it
    await settle();
    expect(agent.stored.keybindings).toEqual({ "app.settings": "Ctrl+," });
  });

  it("does not overwrite the same setting unseen, and saves it when it is set again", async () => {
    start({ chatSize: 15, iconSet: "vscode" });
    const a = await openTab();
    const b = await openTab();
    a.setSetting("chatSize", 17);
    await settle();
    b.setSettings({ chatSize: 12, iconSet: "seti" });
    await settle();
    expect(agent.stored).toMatchObject({ chatSize: 17, iconSet: "seti" }); // the other change stands
    expect(b.getSettings().chatSize).toBe(17);
    expect(b.told).toEqual([["chatSize"]]);
    expect(b.prefsSyncState()).toBe("synced");
    b.setSetting("chatSize", 12);
    await settle();
    expect(agent.stored.chatSize).toBe(12);
    expect(b.told).toHaveLength(1);
  });

  it("says nothing when both tabs set the same value", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    const b = await openTab();
    a.setSetting("chatSize", 17);
    await settle();
    b.setSetting("chatSize", 17);
    await settle();
    expect(b.told).toEqual([]);
    expect(b.prefsSyncState()).toBe("synced");
  });

  it("tells a caller waiting for its change that it was not saved", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    const b = await openTab();
    a.setSetting("chatSize", 17);
    await settle();
    b.setSetting("chatSize", 12);
    const saved = b.waitPrefsSaved();
    await settle();
    expect(await saved).toBe(false);
  });

  it("stores data that grows by itself over the other tab's, without a word", async () => {
    const reply = (count: number) => ({ text: "OK", count, at: count });
    start({ quickReplies: { ok: reply(1) } });
    const a = await openTab();
    const b = await openTab();
    a.setSetting("quickReplies", { ok: reply(2), a: reply(1) });
    await settle();
    b.setSetting("quickReplies", { ok: reply(3), b: reply(1) });
    await settle();
    expect(agent.stored.quickReplies).toEqual({ ok: reply(3), a: reply(1), b: reply(1) });
    expect(b.told).toEqual([]);
  });

  it("merges a repository map by its own rule", async () => {
    const m = await import("./settings/repoMap.ts");
    const a = await openTab();
    const b = await openTab();
    a.setSetting("workItemRepoMap", m.withRepoEntry({}, "jira:A", "web", 100));
    await settle();
    b.setSetting("workItemRepoMap", m.withRepoEntry(m.withRepoEntry({}, "jira:A", "old", 50), "jira:B", "sdk", 200));
    await settle();
    expect(m.liveRepoMap(agent.stored.workItemRepoMap as never)).toEqual({ "jira:A": "web", "jira:B": "sdk" });
    expect(b.told).toEqual([]);
  });

  it("leaves what it does not know alone, and a retired key goes", async () => {
    start({ futureKey: { a: 1 }, autoTitleSuggest: false, assistantAgent: "codex" });
    const a = await openTab();
    agent.stored.futureKey = { a: 2 }; // a newer Console, after this tab read
    a.setSetting("chatSize", 17);
    await settle();
    expect(agent.stored).toMatchObject({ futureKey: { a: 2 }, chatSize: 17 });
    expect(agent.stored).not.toHaveProperty("assistantAgent");
  });

  it("gives up as failed when every try finds another change", async () => {
    const reply = (count: number) => ({ text: "OK", count, at: count });
    start({ quickReplies: { ok: reply(1) } });
    const a = await openTab();
    let n = 0;
    const real = agent.apiJSON;
    agent.apiJSON = async (p, m, b) => {
      agent.stored = { ...agent.stored, quickReplies: { ok: reply(10 + ++n) } }; // always newer than what the tab read
      return real(p, m, b);
    };
    a.setSetting("quickReplies", { ok: reply(50) });
    await settle();
    expect(n).toBe(4);
    expect(a.prefsSyncState()).toBe("failed");
    agent.apiJSON = real;
    a.retryPrefsSync();
    await settle();
    expect(agent.stored.quickReplies).toEqual({ ok: reply(50) });
    expect(a.prefsSyncState()).toBe("synced");
  });
});

describe("a save that failed", { timeout: 60_000 }, () => {
  it("goes out later unless the same setting was changed elsewhere", async () => {
    start({ chatSize: 15, iconSet: "vscode", tabSize: 4 });
    const a = await openTab();
    agent.down = true;
    a.setSettings({ chatSize: 17, iconSet: "seti" });
    await settle();
    expect(a.prefsSyncState()).toBe("failed");
    agent.down = false;
    agent.stored = { ...agent.stored, chatSize: 12, tabSize: 8 };
    await a.refreshUIPrefs();
    await settle();
    expect(agent.stored).toMatchObject({ chatSize: 12, iconSet: "seti", tabSize: 8 });
    expect(a.getSettings()).toMatchObject({ chatSize: 12, iconSet: "seti", tabSize: 8 });
    expect(a.told).toEqual([["chatSize"]]);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it.each([
    ["set to a third value", 19],
    ["set back to the first", 15],
  ])("is this tab's own when only its answer was lost: %s", async (_, next) => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti"); // stores the missing defaults, so that only chatSize is left to compare
    await settle();
    agent.loseAnswer = true;
    a.setSetting("chatSize", 17);
    await settle();
    expect(agent.stored.chatSize).toBe(17);
    expect(a.prefsSyncState()).toBe("failed");
    a.setSetting("chatSize", next);
    await settle();
    expect(agent.stored.chatSize).toBe(next);
    expect(a.getSettings().chatSize).toBe(next);
    expect(a.told).toEqual([]);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("does not hold back the next one for good when it never ends", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    const real = agent.apiJSON;
    agent.apiJSON = async (p, m, b) => {
      agent.apiJSON = real;
      await real(p, m, b); // stored, and never answered
      return new Promise(() => {});
    };
    a.setSetting("chatSize", 17);
    await settle();
    a.setSetting("chatSize", 19);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(agent.stored.chatSize).toBe(17);
    await vi.advanceTimersByTimeAsync(12_000);
    expect(agent.stored.chatSize).toBe(19);
    expect(a.told).toEqual([]);
    expect(a.prefsSyncState()).toBe("synced");
  });
});

describe("an Agent from before the edit route", { timeout: 60_000 }, () => {
  it("is saved to as before, until the workspace restarts", async () => {
    start({ chatSize: 15, futureKey: 1 });
    agent.old = true;
    const a = await openTab();
    a.setSetting("chatSize", 17);
    await settle();
    expect(agent.stored).toMatchObject({ chatSize: 17, futureKey: 1 });
    expect(a.prefsSyncState()).toBe("synced");
    agent.old = false; // restarted
    agent.stored = { ...agent.stored, tabSize: 8 };
    a.setSetting("chatSize", 18);
    await settle();
    expect(agent.requests.filter((r) => r.method === "PUT")).toHaveLength(1);
    expect(agent.stored).toMatchObject({ chatSize: 18, tabSize: 8 });
  });

  it("still gets a repository map merged first, and sent when that read hangs", async () => {
    const m = await import("./settings/repoMap.ts");
    agent.old = true;
    const a = await openTab();
    agent.stored = { workItemRepoMap: { "jira:A": { repo: "web", at: 100 } } };
    a.setSetting("workItemRepoMap", m.withRepoEntry({}, "jira:B", "sdk", 200));
    await settle();
    expect(m.liveRepoMap(agent.stored.workItemRepoMap as never)).toEqual({ "jira:A": "web", "jira:B": "sdk" });
    const read = agent.api;
    agent.api = () => new Promise(() => {});
    a.setSetting("workItemRepoMap", m.withRepoEntry(a.getSettings().workItemRepoMap, "jira:C", "api", 300));
    await vi.advanceTimersByTimeAsync(700);
    expect(m.liveRepoMap(agent.stored.workItemRepoMap as never)).not.toHaveProperty("jira:C");
    await vi.advanceTimersByTimeAsync(5_000);
    expect(m.liveRepoMap(agent.stored.workItemRepoMap as never)).toHaveProperty("jira:C", "api");
    agent.api = read;
  });
});
