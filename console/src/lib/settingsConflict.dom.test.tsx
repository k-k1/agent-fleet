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
async function openTab(owner = "", reload = false): Promise<Tab> {
  if (!reload) localStorage.clear();
  vi.resetModules();
  const s = await import("./settings.ts");
  s.setPrefsOwnerSource(() => owner);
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

  it("is not failed when the last read shows that nothing is left to send", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    let n = 0;
    const real = agent.apiJSON;
    agent.apiJSON = async (p, m, b) => {
      const last = ++n === 4;
      agent.stored = { ...agent.stored, quickReplies: { ok: { text: "OK", count: last ? 50 : 10 + n, at: 1 } } };
      return real(p, m, b);
    };
    a.setSetting("quickReplies", { ok: { text: "OK", count: 50, at: 1 } });
    await settle();
    expect(n).toBe(4);
    expect(a.prefsSyncState()).toBe("synced");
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

describe("what a tab may take for its own", { timeout: 60_000 }, () => {
  // The client hands out one object for an unchanged copy, and the hydrate adds display defaults.
  it("compares with what is stored, not with what it filled in for display", async () => {
    start({ assistantModels: { claude: "opus" }, chatSize: 15 });
    const a = await openTab();
    await a.refreshUIPrefs(); // a second read of the unchanged copy
    a.setSetting("assistantModels", { ...a.getSettings().assistantModels, codex: "gpt-x" });
    await settle();
    expect(agent.stored.assistantModels).toMatchObject({ claude: "opus", codex: "gpt-x" });
    expect(agent.edits()).toHaveLength(1);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("keeps its unsaved changes when a tab of another tenant wrote the shared record", async () => {
    start({ chatSize: 15, iconSet: "vscode" });
    const a = await openTab("t|a");
    agent.stored = { ...agent.stored, chatSize: 17 }; // another device
    localStorage.setItem("af-display-settings-owner", "t2|a");
    a.setSettings({ chatSize: 12, iconSet: "seti" });
    localStorage.setItem("af-display-settings-owner", "t2|a");
    await settle();
    expect(agent.stored).toMatchObject({ chatSize: 17, iconSet: "seti" });
    expect(a.told).toEqual([["chatSize"]]);
    expect(localStorage.getItem("af-display-settings-owner")).toBe("t|a"); // the record is its copy again
  });

  it("never sends the previous owner's settings, and keeps what the new one changed", async () => {
    let owner = "t|a";
    const agentA = start({
      workItemBranchTemplate: "secret/{key}",
      agentLaunchDefaults: { claude: { ...row("opus"), route: { route: "r", connection: "OF_A" } }, codex: row("a-model") },
    });
    const s = await openTab(owner);
    s.setPrefsOwnerSource(() => owner);
    expect(s.getSettings().workItemBranchTemplate).toBe("secret/{key}");
    owner = "t|b";
    const agentB = start({});
    const resync = s.resyncAccumulatedForIdentitySwitch();
    const cur = s.getSettings().agentLaunchDefaults;
    s.setSettings({ iconSet: "seti", agentLaunchDefaults: { ...cur, muse: { ...cur.muse, model: "b-model" } } });
    await resync;
    await settle();
    expect(agentB.stored.iconSet).toBe("seti");
    expect((agentB.stored.agentLaunchDefaults as any).muse.model).toBe("b-model");
    expect(JSON.stringify(agentB.requests)).not.toMatch(/secret|OF_A|a-model/);
    expect(s.getSettings().workItemBranchTemplate).toBe(s.settingsDefaults().workItemBranchTemplate);
    expect(agentA.requests.filter((r) => r.method !== "GET")).toEqual([]);
  });

  it("sends only the field changed before the new owner's copy was read", async () => {
    let owner = "t|a";
    start({ agentLaunchDefaults: { claude: { ...row("a-model"), effort: "high" }, codex: row("a-codex") }, usageChipsPinned: ["a-chip"] });
    const s = await openTab(owner);
    s.setPrefsOwnerSource(() => owner);
    owner = "t|b";
    const agentB = start({ agentLaunchDefaults: { claude: row("b-model") } });
    const resync = s.resyncAccumulatedForIdentitySwitch();
    const cur = s.getSettings().agentLaunchDefaults;
    s.setSetting("agentLaunchDefaults", { ...cur, claude: { ...cur.claude, startMode: "plan" }, codex: { ...cur.codex, startMode: "plan" } });
    s.setSetting("usageChipsPinned", [...s.getSettings().usageChipsPinned, "b-chip"]);
    await resync;
    await settle();
    expect(agentB.stored.agentLaunchDefaults).toMatchObject({ claude: { model: "b-model", effort: "", startMode: "plan" }, codex: { startMode: "plan" } });
    expect(JSON.stringify(agentB.requests)).not.toMatch(/a-model|a-codex|a-chip|"high"/);
    expect(agentB.stored.usageChipsPinned).toEqual(["b-chip"]);
  });

  it("keeps the model of the older key when another field is changed before the read", async () => {
    let owner = "t|a";
    start({ chatSize: 15 });
    const s = await openTab(owner);
    s.setPrefsOwnerSource(() => owner);
    owner = "t|b";
    const agentB = start({ defaultModel: "opus" });
    const resync = s.resyncAccumulatedForIdentitySwitch();
    const cur = s.getSettings().agentLaunchDefaults;
    s.setSetting("agentLaunchDefaults", { ...cur, claude: { ...cur.claude, startMode: "plan" } });
    await resync;
    await settle();
    expect(agentB.stored.agentLaunchDefaults).toMatchObject({ claude: { model: "opus", startMode: "plan" } });
  });

  it("starts the reading dictionary empty for the new owner, so an added line brings no other along", async () => {
    let owner = "t|a";
    start({ ttsUserDict: "a-word=x" });
    const s = await openTab(owner);
    s.setPrefsOwnerSource(() => owner);
    owner = "t|b";
    const agentB = start({});
    const resync = s.resyncAccumulatedForIdentitySwitch();
    s.setSetting("ttsUserDict", s.getSettings().ttsUserDict + "b-word=y");
    await resync;
    await settle();
    expect(agentB.stored.ttsUserDict).toBe("b-word=y");
    expect(JSON.stringify(agentB.requests)).not.toContain("a-word");
  });

  it("still repairs its own lost copy while another tab is between two owners", async () => {
    start({ quickRepliesPinned: ["OK"] });
    const a = await openTab("t|a");
    a.setSetting("iconSet", "seti");
    await settle();
    localStorage.setItem("af-display-settings-owner", "mixed"); // the other tab
    agent.stored = {};
    await a.refreshUIPrefs();
    await settle();
    expect(a.getSettings().quickRepliesPinned).toEqual(["OK"]);
    expect(agent.stored.quickRepliesPinned).toEqual(["OK"]);
  });

  it("neither reads nor sends while the user of a recorded copy is not known, also after a reload", async () => {
    const m = await import("./settings/repoMap.ts");
    start({ workItemRepoMap: m.withRepoEntry({}, "jira:A", "a-repo", 100), ttsUserDict: "a-word=x", readerFont: "a-font" });
    await openTab("t|a");
    const agentB = start({ workItemRepoMap: {}, ttsUserDict: "" });
    const first = await openTab("", true); // whoami failed
    expect(first.getSettings().readerFont).toBe("a-font"); // as on every start before the read
    first.setSettings({ iconSet: "seti", ttsUserDict: "a-word=x\nmore=y" });
    await settle();
    await first.refreshUIPrefs();
    first.retryPrefsSync();
    await settle();
    expect(first.prefsSyncState()).not.toBe("synced"); // not saved, and not said to be
    await vi.advanceTimersByTimeAsync(130_000);
    expect(first.prefsSyncState()).toBe("failed"); // shown when it lasts
    expect(localStorage.getItem("af-display-settings-owner")).toBe("mixed");
    first.cancelPrefsTimersForTest();

    let owner = "";
    const again = await openTab("", true);
    again.setPrefsOwnerSource(() => owner);
    again.setSetting("iconSet", "vscode");
    await settle();
    expect(agentB.requests).toEqual([]);

    owner = "t|b"; // whoami answered: somebody else
    await again.resyncAccumulatedForIdentitySwitch();
    again.setSetting("chatSize", 17);
    await settle();
    expect(agentB.stored).toMatchObject({ chatSize: 17, workItemRepoMap: {}, ttsUserDict: "" });
    expect(JSON.stringify(agentB.requests)).not.toMatch(/a-repo|a-word|a-font/);
  });

  it("does not vouch for the copy in the moment between whoami's answer and the switch", async () => {
    start({ readerFont: "a-font" });
    await openTab("t|a");
    start({ chatSize: 15 });
    let owner = "";
    const s = await openTab("", true);
    s.setPrefsOwnerSource(() => owner);
    owner = "t|b";
    s.setSetting("theme", "light");
    expect(localStorage.getItem("af-display-settings-owner")).toBe("mixed");
    s.cancelPrefsTimersForTest();
  });

  it("does not write an unknown user's settings under the owner that another tab recorded", async () => {
    start({ readerFont: "own-font" });
    const s = await openTab(""); // no record yet
    localStorage.setItem("af-display-settings-owner", "t|b");
    s.setSetting("theme", "light");
    expect(localStorage.getItem("af-display-settings-owner")).toBe("mixed");
    // Without a record at its start, the tab reads and saves as in a deployment that names no user.
    await settle();
    agent.stored = { ...agent.stored, chatSize: 19 };
    await s.refreshUIPrefs();
    expect(s.getSettings().chatSize).toBe(19);
    s.setSetting("iconSet", "seti");
    await settle();
    expect(agent.stored.iconSet).toBe("seti");
    expect(s.prefsSyncState()).toBe("synced");
  });

  it("writes its own copy with the record when the user turns out to be its owner", async () => {
    start({ readerFont: "a-font" });
    await openTab("t|a");
    let owner = "";
    const s = await openTab("", true);
    s.setPrefsOwnerSource(() => owner);
    // Another tab stores its own owner's settings meanwhile.
    const other = { ...JSON.parse(localStorage.getItem("af-display-settings")!), readerFont: "b-font" };
    localStorage.setItem("af-display-settings", JSON.stringify(other));
    localStorage.setItem("af-display-settings-owner", "t|b");
    owner = "t|a";
    agent.down = true;
    await s.resyncAccumulatedForIdentitySwitch();
    expect(localStorage.getItem("af-display-settings-owner")).toBe("t|a");
    expect(localStorage.getItem("af-display-settings")).not.toContain("b-font");
    s.cancelPrefsTimersForTest();
  });

  it.each(["the switch", "a refresh before it", "nobody"])("keeps the local copy, and what was changed on it, when the user turns out to be its owner (seen by %s)", async (by) => {
    start({ quickRepliesPinned: ["OK"], ttsUserDict: "a-word=x" });
    await openTab("t|a");
    agent.stored = { chatSize: 15 }; // the server lost them
    let owner = "";
    const s = await openTab("", true);
    s.setPrefsOwnerSource(() => owner);
    s.setSetting("ttsUserDict", s.getSettings().ttsUserDict + "\nmore=y");
    await settle();
    expect(s.prefsSyncState()).toBe("pending");
    owner = "t|a"; // whoami answered
    await (by === "the switch" ? s.resyncAccumulatedForIdentitySwitch() : by === "nobody" ? vi.advanceTimersByTimeAsync(5_000) : s.refreshUIPrefs());
    await settle();
    expect(agent.stored).toMatchObject({ quickRepliesPinned: ["OK"], ttsUserDict: "a-word=x\nmore=y", chatSize: 15 });
    expect(s.prefsSyncState()).toBe("synced");
    expect(localStorage.getItem("af-display-settings-owner")).toBe("t|a");
  });

  const OWNER = "af-display-settings-owner";
  const COPY = "af-display-settings";
  const SEAL = "af-display-settings-seal";

  it.each(["before the first read", "while it waits"])("knows whose settings it started from when another tab replaces the record %s", async (when) => {
    start({ quickRepliesPinned: ["a-pin"], ttsUserDict: "a-word=x" });
    await openTab("t|a");
    const agentB = start({ chatSize: 15 });
    let owner = "";
    const replace = () => {
      localStorage.setItem(COPY, JSON.stringify({ chatSize: 15 }));
      localStorage.setItem(OWNER, "t|b");
    };
    vi.resetModules();
    const s = await import("./settings.ts");
    s.setPrefsOwnerSource(() => owner);
    if (when === "before the first read") replace();
    await s.hydrateUIPrefs();
    replace();
    owner = "t|b";
    await s.resyncAccumulatedForIdentitySwitch();
    s.setSetting("iconSet", "seti");
    await settle();
    expect(agentB.stored.iconSet).toBe("seti");
    expect(JSON.stringify(agentB.requests)).not.toMatch(/a-pin|a-word/);
  });

  it("goes on waiting when another tab removes the record, and over a tenant switch", async () => {
    start({ quickRepliesPinned: ["a-pin"] });
    await openTab("t|a");
    const agentB = start({ chatSize: 15 });
    const s = await openTab("", true);
    localStorage.removeItem(OWNER);
    await s.refreshUIPrefs();
    await s.resyncAccumulatedForIdentitySwitch(); // another tenant, the user still not known
    s.setSetting("iconSet", "seti");
    await settle();
    await s.refreshUIPrefs();
    expect(agentB.requests).toEqual([]);
    expect(s.prefsSyncState()).not.toBe("synced");
    expect(localStorage.getItem(OWNER)).toBe("mixed");
    s.cancelPrefsTimersForTest();
  });

  it("keeps what was changed when a read sees the user before the switch does", async () => {
    start({ ttsUserDict: "a-word=x" });
    await openTab("t|a");
    let owner = "";
    const s = await openTab("", true);
    s.setPrefsOwnerSource(() => owner);
    s.setSetting("ttsUserDict", "a-word=x\nmore=y");
    owner = "t|a";
    const read = s.refreshUIPrefs(); // not answered yet
    const resync = s.resyncAccumulatedForIdentitySwitch();
    expect(s.getSettings().ttsUserDict).toContain("more=y");
    await Promise.all([read, resync]);
    await s.resyncAccumulatedForIdentitySwitch(); // nor after the read
    await settle();
    expect(agent.stored.ttsUserDict).toBe("a-word=x\nmore=y");
    owner = "t|b"; // a real switch afterwards
    const agentB = start({ chatSize: 15 });
    const switched = s.resyncAccumulatedForIdentitySwitch();
    expect(s.getSettings().ttsUserDict).toBe(""); // at once, not only with the read
    await switched;
    s.setSetting("iconSet", "seti");
    await settle();
    expect(JSON.stringify(agentB.requests)).not.toContain("a-word");
  });

  it.each([COPY, OWNER])("does not put its name on another owner's copy when the browser refuses to store %s", async (refused) => {
    start({ readerFont: "a-font" });
    const s = await openTab("t|a");
    localStorage.setItem(COPY, JSON.stringify({ ttsUserDict: "b-word=x" }));
    localStorage.setItem(OWNER, "t|b");
    const real = Storage.prototype.setItem;
    const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k, v) {
      if (k === refused) throw new DOMException("full", "QuotaExceededError");
      real.call(this, k, v);
    });
    s.setSetting("iconSet", "seti");
    await settle();
    await s.refreshUIPrefs();
    spy.mockRestore();
    expect(localStorage.getItem(COPY)).toContain("b-word");
    expect(localStorage.getItem(OWNER)).not.toBe("t|a");
  });

  it("reads after a reload without a login too, once the tenant was switched", async () => {
    let owner = "t1|local";
    start({ chatSize: 15 });
    const s = await openTab(owner);
    s.setPrefsOwnerSource(() => owner);
    owner = "t2|local";
    agent.down = true;
    await s.resyncAccumulatedForIdentitySwitch();
    expect(localStorage.getItem(OWNER)).toBe("mixed");
    s.cancelPrefsTimersForTest();
    start({ chatSize: 19 });
    const again = await openTab(owner, true);
    expect(again.getSettings().chatSize).toBe(19);
    expect(localStorage.getItem(OWNER)).toBe("t2|local");
  });

  it.each(["before", "after"])("takes the copy for nobody's when another owner's tab wrote it just %s this one", async (order) => {
    start({ quickRepliesPinned: ["a-pin"] });
    const a = await openTab("t|a");
    start({ chatSize: 15 });
    const b = await openTab("t|b", true);
    a.setSetting("iconSet", "seti"); // the copy and the record are a's
    const real = Storage.prototype.setItem;
    let raced = false;
    const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k, v) {
      const now = k === COPY && !raced;
      if (now) raced = true;
      if (now && order === "before") b.setSetting("chatSize", 16);
      real.call(this, k, v);
      if (now && order === "after") b.setSetting("chatSize", 16);
    });
    a.setSetting("iconSet", "vscode");
    spy.mockRestore();
    expect(raced).toBe(true);
    a.cancelPrefsTimersForTest();
    b.cancelPrefsTimersForTest();
    for (const owner of ["t|a", "t|b"]) {
      const kept = { ...localStorage };
      const server = start({ chatSize: 15 });
      const next = await openTab(owner, true);
      next.setSetting("iconSet", "seti");
      await settle();
      expect(server.stored.iconSet).toBe("seti");
      expect(JSON.stringify(server.requests)).not.toContain("a-pin");
      for (const [k, v] of Object.entries(kept)) localStorage.setItem(k, v);
    }
  });

  it("does not take the copy it read for the owner that a first write with a seal records meanwhile", async () => {
    start({ quickRepliesPinned: ["a-pin"] });
    await openTab("t|a");
    const server = start({ chatSize: 15 });
    const b = await openTab("t|b", true); // has the settings of b
    const own = { ...localStorage };
    // The stored copy is a's again, as an older Console left it.
    localStorage.setItem(COPY, JSON.stringify({ quickRepliesPinned: ["a-pin"] }));
    localStorage.setItem(OWNER, "t|a");
    localStorage.removeItem(SEAL);
    expect(own[COPY]).not.toContain("a-pin");
    // b stores its settings, up to the last step, between the starting tab's read of the copy and of
    // the record.
    const get = Storage.prototype.getItem;
    const set = Storage.prototype.setItem;
    let read = false;
    let recorded = false;
    vi.resetModules();
    const gets = vi.spyOn(Storage.prototype, "getItem").mockImplementation(function (this: Storage, k) {
      const v = get.call(this, k);
      if (k !== COPY || read) return v;
      read = true;
      const sets = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, key, value) {
        if (recorded) return; // not there yet when the starting tab goes on
        set.call(this, key, value);
        recorded = key === OWNER && value === "t|b";
      });
      b.setSetting("iconSet", "vscode");
      sets.mockRestore();
      return v;
    });
    const s = await import("./settings.ts");
    gets.mockRestore();
    expect(recorded).toBe(true);
    b.cancelPrefsTimersForTest();
    expect(s.getSettings().quickRepliesPinned).toEqual(["a-pin"]);
    s.setPrefsOwnerSource(() => "t|b");
    await s.hydrateUIPrefs();
    await settle();
    expect(s.getSettings().quickRepliesPinned).toEqual([]);
    expect(JSON.stringify(server.requests)).not.toContain("a-pin");
  });

  it.each(["the first read", "a save"])("reads for the user who becomes known during %s", async (during) => {
    let owner = "";
    localStorage.clear();
    vi.resetModules();
    const s = await import("./settings.ts");
    s.setPrefsOwnerSource(() => owner);
    if (during === "a save") {
      await s.hydrateUIPrefs();
      await settle();
      s.setSetting("iconSet", "seti");
      const send = agent.apiJSON;
      let release!: () => void;
      const gate = new Promise<void>((r) => (release = r));
      agent.apiJSON = async (...args) => {
        await gate;
        return send(...args);
      };
      await settle();
      owner = "t|local";
      s.readForKnownOwner();
      release();
    } else {
      const boot = s.hydrateUIPrefs();
      owner = "t|local";
      await boot;
      s.readForKnownOwner(); // as the shell does once it has booted
    }
    await settle();
    expect(localStorage.getItem(OWNER)).toBe("t|local");
    expect(s.prefsSyncState()).toBe("synced");
    const asked = agent.requests.length;
    s.readForKnownOwner();
    await settle();
    expect(agent.requests.length).toBe(asked); // nothing left to read
  });

  it("keeps a change whose save failed before the user was known, without the rest of a copy of nobody", async () => {
    let owner = "";
    localStorage.clear();
    localStorage.setItem(COPY, JSON.stringify({ hiddenModels: { claude: ["cached"] }, claudeCustomModels: ["cached-model"] }));
    vi.resetModules();
    start({ chatSize: 15 });
    const s = await import("./settings.ts");
    s.setPrefsOwnerSource(() => owner);
    await s.hydrateUIPrefs();
    await settle();
    s.setSettings({ ttsUserDict: "word=x", hiddenModels: { claude: ["cached"], codex: ["mine"] } });
    agent.down = true;
    await settle();
    expect(s.prefsSyncState()).toBe("failed");
    agent.down = false;
    agent.stored = { chatSize: 15 };
    owner = "t|local";
    s.readForKnownOwner();
    await settle();
    expect(s.getSettings().ttsUserDict).toBe("word=x");
    expect(agent.stored).toMatchObject({ ttsUserDict: "word=x", hiddenModels: { codex: ["mine"] } });
    expect(JSON.stringify(agent.stored)).not.toContain("cached");
    expect(s.prefsSyncState()).toBe("synced");
  });

  it("tries the first read for a user who became known again when it fails", async () => {
    let owner = "";
    localStorage.clear();
    vi.resetModules();
    const s = await import("./settings.ts");
    s.setPrefsOwnerSource(() => owner);
    await s.hydrateUIPrefs();
    await settle();
    owner = "t|local";
    agent.down = true;
    s.readForKnownOwner();
    await settle();
    agent.down = false;
    await vi.advanceTimersByTimeAsync(3_000);
    expect(localStorage.getItem(OWNER)).toBe("t|local");
    // Once it is read, a later failure waits for the focus, as before.
    agent.down = true;
    await s.refreshUIPrefs();
    const asked = agent.requests.length;
    await vi.advanceTimersByTimeAsync(130_000);
    expect(agent.requests.length).toBe(asked);
  });

  it("still takes a copy that an older Console wrote, which has no seal", async () => {
    start({ quickRepliesPinned: ["OK"] });
    await openTab("t|a");
    localStorage.removeItem(SEAL);
    agent.stored = { chatSize: 15 }; // the server lost it
    await openTab("t|a", true);
    await settle();
    expect(agent.stored.quickRepliesPinned).toEqual(["OK"]);
  });

  it("drops the local copy when the user turns out to be another one", async () => {
    start({ quickRepliesPinned: ["a-pin"], readerFont: "a-font" });
    await openTab("t|a");
    const agentB = start({ chatSize: 15 });
    let owner = "";
    const s = await openTab("", true);
    s.setPrefsOwnerSource(() => owner);
    owner = "t|b";
    const resync = s.resyncAccumulatedForIdentitySwitch();
    expect(s.getSettings().quickRepliesPinned).toEqual([]); // at once, not only with the read
    await resync;
    s.setSetting("iconSet", "seti");
    await settle();
    expect(agentB.stored.iconSet).toBe("seti");
    expect(JSON.stringify(agentB.requests)).not.toMatch(/a-pin|a-font/);
  });

  it("keeps the model of the older key when a new browser changes another field before its first read", async () => {
    start({ defaultModel: "opus" });
    localStorage.clear();
    vi.resetModules();
    const s = await import("./settings.ts");
    s.setPrefsOwnerSource(() => "t|a");
    const cur = s.getSettings().agentLaunchDefaults;
    s.setSetting("agentLaunchDefaults", { ...cur, claude: { ...cur.claude, startMode: "plan" } });
    await s.hydrateUIPrefs();
    await settle();
    expect(agent.stored.agentLaunchDefaults).toMatchObject({ claude: { model: "opus", startMode: "plan" } });
  });

  it("does not bring back a default route that is gone on the server with an edit before the first read", async () => {
    start({ agentLaunchDefaults: { claude: { ...row("sonnet"), route: { route: "r", connection: "old-conn" } } } });
    await openTab("t|a");
    agent.stored = { defaultModel: "opus" };
    vi.resetModules();
    const s = await import("./settings.ts");
    s.setPrefsOwnerSource(() => "t|a");
    const cur = s.getSettings().agentLaunchDefaults;
    expect(JSON.stringify(cur)).toContain("old-conn");
    s.setSetting("agentLaunchDefaults", { ...cur, claude: { ...cur.claude, startMode: "plan" } });
    await s.hydrateUIPrefs();
    await settle();
    expect(agent.stored.agentLaunchDefaults).toMatchObject({ claude: { model: "opus", startMode: "plan" } });
    expect(JSON.stringify(agent.stored)).not.toContain("old-conn");
  });

  it("counts a copy without what the Agent drops from it", async () => {
    start({ memoryReview: "z".repeat(30_000), ttsUserDict: "x".repeat(20_000) });
    const a = await openTab();
    a.setSettings({ readerFont: "y".repeat(30_000), chatSize: 17 });
    await settle();
    expect(String(agent.stored.readerFont)).toHaveLength(30_000);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("does not take the previous owner's settings for the new one's after a reload before the read", async () => {
    let owner = "t|a";
    start({ readerFont: "a-font" });
    const s = await openTab(owner);
    s.setPrefsOwnerSource(() => owner);
    owner = "t|b";
    const agentB = start({});
    agentB.down = true;
    await s.resyncAccumulatedForIdentitySwitch();
    s.setSetting("theme", "light"); // writes the whole local copy
    s.cancelPrefsTimersForTest();
    agentB.down = false;
    const again = await openTab(owner, true);
    again.setSetting("iconSet", "seti");
    await settle();
    expect(agentB.stored.iconSet).toBe("seti");
    expect(JSON.stringify(agentB.requests)).not.toContain("a-font");
    expect(again.getSettings().theme).toBe("light");
    expect(localStorage.getItem("af-display-settings-owner")).toBe("t|b");
  });

  it("follows a setting that another device took away, but restores a copy that was lost whole", async () => {
    start({ quickRepliesPinned: ["OK"], chatSize: 15 });
    const a = await openTab("t|a");
    a.setSetting("iconSet", "seti");
    await settle();
    const { quickRepliesPinned: _, ...rest } = agent.stored;
    agent.stored = rest;
    a.setSetting("quickRepliesPinned", ["OK", "go"]);
    await settle();
    expect(a.told).toEqual([["quickRepliesPinned"]]);
    expect(a.getSettings().quickRepliesPinned).toEqual([]);
    a.setSetting("quickRepliesPinned", ["go"]);
    await settle();
    agent.stored = {};
    await a.refreshUIPrefs();
    await settle();
    expect(agent.stored.quickRepliesPinned).toEqual(["go"]);
  });

  it("stops waiting for a read that is never answered", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    const real = agent.api;
    agent.api = () => new Promise(() => {});
    const read = a.hydrateUIPrefs();
    agent.api = real;
    await vi.advanceTimersByTimeAsync(31_000);
    expect(await read).toBe(false);
  });

  it("does not send again the entry of a map that did fit", async () => {
    const host = (count: number, pad = "") => ({ count, at: 1, pad });
    start({ ssmHostUsage: { old: host(1) }, ttsUserDict: "x".repeat(50_000) });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    a.setSetting("ssmHostUsage", { old: host(2), big: host(1, "y".repeat(20_000)) } as any);
    await settle();
    expect((agent.stored.ssmHostUsage as any).old.count).toBe(2);
    expect(a.prefsSyncState()).toBe("failed");
    agent.stored = { ...agent.stored, ssmHostUsage: { old: host(3) } }; // another device
    a.retryPrefsSync();
    await settle();
    expect((agent.stored.ssmHostUsage as any).old.count).toBe(3);
  });

  it("reads again when the copy grew elsewhere, and stores what fits then", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    agent.stored = { ...agent.stored, ttsUserDict: "x".repeat(40_000) };
    a.setSettings({ readerFont: "y".repeat(30_000), chatSize: 17 });
    await settle();
    expect(agent.stored.chatSize).toBe(17);
    expect(a.prefsSyncState()).toBe("failed");
  });

  it("leaves out more when the Agent counts more than this tab does", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    const real = agent.apiJSON;
    agent.apiJSON = (p, m, b) =>
      JSON.stringify(b).length > 5_000 ? Promise.resolve({ error: { code: "too_large", message: "" } }) : real(p, m, b);
    a.setSettings({ readerFont: "y".repeat(6_000), chatSize: 17 });
    await settle();
    expect(agent.stored.chatSize).toBe(17);
    expect(a.prefsSyncState()).toBe("failed");
  });

  it("follows a list that another tab emptied, and does not put it back with an entry of its own", async () => {
    start({ quickRepliesPinned: ["OK"], keybindings: { "app.palette": "Ctrl+P" } });
    const a = await openTab();
    const b = await openTab();
    a.setSettings({ quickRepliesPinned: [], keybindings: {} });
    await settle();
    b.setSettings({ quickRepliesPinned: ["OK", "go"], keybindings: { "app.palette": "Ctrl+P", "app.settings": "Ctrl+," } });
    await settle();
    expect(agent.stored.quickRepliesPinned).toEqual([]);
    expect(agent.stored.keybindings).toEqual({ "app.settings": "Ctrl+," });
    expect(b.told).toEqual([["quickRepliesPinned"]]);
  });

  it("stores the changes that fit when all together do not", async () => {
    start({ ttsUserDict: "x".repeat(40_000), termSize: 13 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    a.setSettings({ readerFont: "y".repeat(30_000), termSize: 14 });
    await settle();
    expect(agent.stored.termSize).toBe(14);
    expect(a.prefsSyncState()).toBe("failed"); // the large one is on this tab only
    a.setSetting("tabSize", 2);
    await settle();
    expect(agent.stored.tabSize).toBe(2);
    expect(a.prefsSyncState()).toBe("failed");
    a.setSetting("ttsUserDict", "");
    await settle();
    expect(String(agent.stored.readerFont)).toHaveLength(30_000);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("does not tell a waiting caller that its change was saved when the user or tenant changed", async () => {
    let owner = "t|a";
    start({ chatSize: 15 });
    const s = await openTab(owner);
    s.setPrefsOwnerSource(() => owner);
    s.setSetting("chatSize", 17);
    const saved = s.waitPrefsSaved();
    owner = "t|b";
    await s.resyncAccumulatedForIdentitySwitch();
    expect(await saved).toBe(false);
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
    // Set back to the first value, the unanswered edit would fit again if it was not that one.
    expect(a.prefsSyncState()).toBe(next === 15 ? "pending" : "synced");
    await vi.advanceTimersByTimeAsync(95_000);
    expect(a.prefsSyncState()).toBe("synced");
    expect(agent.stored.chatSize).toBe(next);
  });

  /** The next edit is not answered; `store` decides when it reaches the Agent. */
  const hang = () => {
    const real = agent.apiJSON;
    let store = async (): Promise<unknown> => undefined;
    agent.apiJSON = (p, m, b) => {
      agent.apiJSON = real;
      store = () => real(p, m, b);
      return new Promise(() => {});
    };
    return () => store();
  };

  it("ends by itself, and a change made meanwhile goes out after it", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    const store = hang();
    a.setSetting("chatSize", 17);
    await settle();
    await store(); // stored, and never answered
    a.setSetting("chatSize", 19);
    await vi.advanceTimersByTimeAsync(20_000);
    expect(agent.stored.chatSize).toBe(17);
    await vi.advanceTimersByTimeAsync(12_000);
    expect(agent.stored.chatSize).toBe(19);
    expect(a.told).toEqual([]);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("is shown as failed when nothing answers, and can be sent again", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    hang();
    a.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(32_000);
    expect(a.prefsSyncState()).toBe("failed");
    a.retryPrefsSync();
    await settle();
    expect(agent.stored.chatSize).toBe(17);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("does not win over the member's later change when it arrives late", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    const store = hang();
    a.setSetting("chatSize", 17);
    await settle();
    a.setSetting("chatSize", 15); // back again; the server still holds 15
    await vi.advanceTimersByTimeAsync(35_000);
    expect(a.prefsSyncState()).toBe("pending"); // the first edit may still arrive
    await store();
    expect(agent.stored.chatSize).toBe(17);
    await vi.advanceTimersByTimeAsync(90_000);
    expect(agent.stored.chatSize).toBe(15);
    expect(a.getSettings().chatSize).toBe(15);
    expect(a.told).toEqual([]);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it.each([
    ["another value", 19],
    ["the same value again", 17],
  ])("does not win when %s was saved in between", async (_, between) => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    const store = hang();
    a.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(31_000);
    a.setSetting("chatSize", between);
    a.retryPrefsSync();
    await settle();
    expect(agent.stored.chatSize).toBe(between);
    await a.refreshUIPrefs(); // a read must not take the first edit for settled
    a.setSetting("chatSize", 15);
    await settle();
    expect(agent.stored.chatSize).toBe(15);
    await store();
    expect(agent.stored.chatSize).toBe(17);
    await vi.advanceTimersByTimeAsync(95_000);
    expect(agent.stored.chatSize).toBe(15);
    expect(a.told).toEqual([]);
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("does not win after another device stored the same value", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    const store = hang();
    a.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(31_000);
    agent.stored = { ...agent.stored, chatSize: 17 };
    await a.refreshUIPrefs();
    a.setSetting("chatSize", 15);
    await settle();
    await store();
    expect(agent.stored.chatSize).toBe(17);
    await vi.advanceTimersByTimeAsync(95_000);
    expect(agent.stored.chatSize).toBe(15);
    expect(a.getSettings().chatSize).toBe(15);
  });

  it("does not win for any of its settings when a later change makes it fit again", async () => {
    start({ chatSize: 15, tabSize: 4 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    const store = hang();
    a.setSettings({ chatSize: 17, tabSize: 8 });
    await vi.advanceTimersByTimeAsync(31_000);
    a.setSettings({ chatSize: 15, tabSize: 2 });
    await settle();
    a.setSetting("tabSize", 4);
    await settle();
    await store();
    expect(agent.stored).toMatchObject({ chatSize: 17, tabSize: 8 });
    await vi.advanceTimersByTimeAsync(95_000);
    expect(agent.stored).toMatchObject({ chatSize: 15, tabSize: 4 });
    expect(a.getSettings()).toMatchObject({ chatSize: 15, tabSize: 4 });
    expect(a.prefsSyncState()).toBe("synced");
  });

  it("is watched again, and shown as pending, when another device makes it fit", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    hang();
    a.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(31_000);
    a.setSetting("chatSize", 19);
    await settle();
    expect(a.prefsSyncState()).toBe("synced");
    agent.stored = { ...agent.stored, chatSize: 15 };
    await a.refreshUIPrefs();
    expect(a.getSettings().chatSize).toBe(15);
    expect(a.prefsSyncState()).toBe("pending");
    await vi.advanceTimersByTimeAsync(95_000);
    expect(a.prefsSyncState()).toBe("synced");
    expect(agent.stored.chatSize).toBe(15);
  });

  it("is over once it is too old to arrive", async () => {
    start({ chatSize: 15 });
    const a = await openTab();
    a.setSetting("iconSet", "seti");
    await settle();
    hang();
    a.setSetting("chatSize", 17);
    await settle();
    a.setSetting("chatSize", 15);
    await vi.advanceTimersByTimeAsync(125_000);
    expect(a.prefsSyncState()).toBe("synced");
    const n = agent.requests.length;
    await vi.advanceTimersByTimeAsync(300_000);
    expect(agent.requests).toHaveLength(n);
  });

});

describe("an Agent from before the edit route", { timeout: 60_000 }, () => {
  it("is saved to by an edit when the workspace restarts between the two requests", async () => {
    start({ chatSize: 15, tabSize: 4 });
    agent.old = true;
    const a = await openTab();
    const send = agent.apiJSON;
    agent.apiJSON = async (...args) => {
      const answer = await send(...args);
      if (agent.old) agent.stored = { ...agent.stored, tabSize: 8 }; // another device, too
      agent.old = false;
      return answer;
    };
    a.setSetting("chatSize", 17);
    await settle();
    expect(agent.requests.map((r) => r.method).slice(-4)).toEqual(["POST", "PUT", "GET", "POST"]);
    expect(agent.stored).toMatchObject({ chatSize: 17, tabSize: 8 });
    expect(a.prefsSyncState()).toBe("synced");
  });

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
