// Regression guard for the paths through which server-synced settings (ui-prefs) could
// silently disappear.
//
// Damage: right after a workspace restart (GET returning 502), sending a single reply from a
// surface whose localStorage was empty (just logged out, another browser, a dev Console on a
// different origin) turned the save of the learned chip into a PUT of the whole default set,
// wiping the server's learned suggestions, pins and usage counts at once. Server-first hydrate
// then propagated that to every device.
//
// Three promises are pinned here:
//   1. Do not save while the server copy has never been read (send everything once it lands).
//   2. Never let an empty server value flatten non-empty local accumulated data (push it back
//      instead).
//   3. Ordinary cross-device settings sync still works (the guard did not break syncing).
import { describe, it, expect, beforeAll, beforeEach, afterEach, vi } from "vitest";

const apiMock = vi.fn();
const apiJSONMock = vi.fn();
// A save reaches the mock as the PUT of the copy it leaves stored (test/prefsServer.ts).
vi.mock("../core/api/client.ts", async () => {
  const { api, apiJSON } = (await import("../test/prefsServer.ts")).editsAsPut(apiMock, apiJSONMock);
  return { api, apiJSON };
});

const SETTINGS_KEY = "af-display-settings";
const learned = { "ok": { text: "OK", count: 9, at: 1 }, "commit して": { text: "commit して", count: 4, at: 2 } };

// settings.ts is single global state read from localStorage at import time, so rebuild the
// whole module for every case.
async function freshSettings(local: Record<string, unknown> = {}) {
  localStorage.setItem(SETTINGS_KEY, JSON.stringify(local));
  vi.resetModules();
  return await import("./settings.ts");
}

// The first import in a worker pays the cold transform, which under load is over one test's 5 s.
beforeAll(async () => {
  await import("./settings.ts");
}, 60_000);

beforeEach(() => {
  vi.useFakeTimers();
  apiMock.mockReset();
  apiJSONMock.mockReset().mockResolvedValue({});
  localStorage.clear();
});

afterEach(() => {
  vi.useRealTimers();
});

describe("ui-prefs: no saving until the server copy has been read", () => {
  it("keeps quiet while the server copy is unreadable, then sends once it lands", async () => {
    // This is the shape CP returns while the workspace is starting: api() resolves with
    // {error} instead of throwing.
    apiMock.mockResolvedValueOnce({ error: { code: "http_502", message: "workspace agent unreachable" } });
    const s = await freshSettings({}); // localStorage empty too, so locally this is DEFAULTS

    expect(await s.hydrateUIPrefs()).toBe(false);
    expect(s.uiPrefsLoaded()).toBe(false);

    s.setSetting("iconSet", "seti");
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).not.toHaveBeenCalled(); // defaults must not flatten the server

    // After recovery: once the real server data is readable, send the pending change once.
    apiMock.mockResolvedValueOnce({ quickReplies: learned, chatSize: 16 });
    expect(await s.hydrateUIPrefs()).toBe(true);
    expect(s.uiPrefsLoaded()).toBe(true);
    expect(s.getSettings().quickReplies).toEqual(learned); // the server's learned data arrives
    expect(s.getSettings().chatSize).toBe(16);
    expect(s.getSettings().iconSet).toBe("seti"); // the pending local change survives too

    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    const [path, method, body] = apiJSONMock.mock.calls[0] as [string, string, Record<string, unknown>];
    expect([path, method]).toEqual(["api/env/ui-prefs", "PUT"]);
    expect(body.quickReplies).toEqual(learned);
    expect(body.iconSet).toBe("seti");
  });

  it("keeps saving normally once the server copy has been read", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    expect(await s.hydrateUIPrefs()).toBe(true); // an empty {} counts as read: a new user

    s.setSetting("iconSet", "material");
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
  });
});

describe("ui-prefs: an empty value never flattens accumulated data", () => {
  it("never lets an emptied server copy wipe learned replies, and pushes them back", async () => {
    const s = await freshSettings({ quickReplies: learned, quickRepliesPinned: ["OK"], iconSet: "seti" });
    // The server as it looked after the incident (the whole default set). Ordinary keys are
    // adopted, accumulated data is not.
    apiMock.mockResolvedValueOnce({ quickReplies: {}, quickRepliesPinned: [], iconSet: "vscode" });

    expect(await s.hydrateUIPrefs()).toBe(true);
    expect(s.getSettings().quickReplies).toEqual(learned);
    expect(s.getSettings().quickRepliesPinned).toEqual(["OK"]);
    expect(s.getSettings().iconSet).toBe("vscode"); // non-accumulated keys stay server-first

    // Self-heal: push the locally held learned data back to the server.
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    const body = apiJSONMock.mock.calls[0][2] as Record<string, unknown>;
    expect(body.quickReplies).toEqual(learned);
    expect(body.quickRepliesPinned).toEqual(["OK"]);
  });

  it("still adopts a populated server copy of the same keys", async () => {
    const s = await freshSettings({ quickReplies: { ok: { text: "OK", count: 1, at: 1 } } });
    apiMock.mockResolvedValueOnce({ quickReplies: learned });

    expect(await s.hydrateUIPrefs()).toBe(true);
    expect(s.getSettings().quickReplies).toEqual(learned); // growth from another device arrives
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).not.toHaveBeenCalled(); // nothing to push back once it was adopted
  });

});

// Damage: working sets created under one account stayed in memory after switching to another
// account in the same browser/workspace, and the "never flatten with empty" self-heal above
// wrote them back into the new account's ui-prefs.json. An identity/tenant switch must bypass
// that self-heal first.
describe("ui-prefs: an owner switch never leaks the previous owner's accumulated data", () => {
  it("clears every accumulated key locally instead of showing the previous owner's data", async () => {
    const s = await freshSettings({ workingSets: [{ id: "g1", name: "旧アカウントのグループ", repos: [], convs: [], sessions: [], schedules: [] }] });
    apiMock.mockResolvedValueOnce({}); // the new owner's server value is still empty, as it should be
    s.setPrefsOwnerSource(() => "t2|u1");
    void s.resyncAccumulatedForIdentitySwitch();
    // Local state is already empty before the hydrate response arrives: the previous owner's
    // working sets must never appear on the new owner's screen, not even for a frame.
    expect(s.getSettings().workingSets).toEqual([]);
  });

  it("does not restore the previous owner's data via the empty-server self-heal path", async () => {
    const s = await freshSettings({ workingSets: [{ id: "g1", name: "旧アカウントのグループ", repos: [], convs: [], sessions: [], schedules: [] }] });
    apiMock.mockResolvedValueOnce({}); // the new owner really is empty
    s.setPrefsOwnerSource(() => "t2|u1");
    await s.resyncAccumulatedForIdentitySwitch();
    expect(s.getSettings().workingSets).toEqual([]);
    await vi.advanceTimersByTimeAsync(1_000);
    // If the restore path fired by mistake, the old account's working sets would be pushed here.
    expect(apiJSONMock).not.toHaveBeenCalled();
  });

  it("adopts the new owner's own accumulated data, not the previous owner's", async () => {
    const s = await freshSettings({ workingSets: [{ id: "g1", name: "旧アカウントのグループ", repos: [], convs: [], sessions: [], schedules: [] }] });
    apiMock.mockResolvedValueOnce({ workingSets: [{ id: "g2", name: "新アカウントのグループ", repos: [], convs: [], sessions: [], schedules: [] }] });
    s.setPrefsOwnerSource(() => "t2|u1");
    await s.resyncAccumulatedForIdentitySwitch();
    expect(s.getSettings().workingSets).toEqual([{ id: "g2", name: "新アカウントのグループ", repos: [], convs: [], sessions: [], schedules: [] }]);
  });

  it("discards a pending debounced save instead of sending the previous owner's value to the new owner", async () => {
    const s = await freshSettings({});
    apiMock.mockResolvedValueOnce({});
    await s.hydrateUIPrefs();
    s.setSetting("workingSets", [{ id: "g1", name: "旧アカウントのグループ", repos: [], convs: [], sessions: [], schedules: [] }]); // scheduled to save in 600ms
    apiMock.mockResolvedValueOnce({});
    s.setPrefsOwnerSource(() => "t2|u1");
    await s.resyncAccumulatedForIdentitySwitch(); // the pending save must be discarded here
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).not.toHaveBeenCalled();
  });

  it("covers every ACCUMULATED key generically (no per-key wiring needed for new ones)", async () => {
    const s = await freshSettings({
      quickReplies: learned,
      quickRepliesPinned: ["OK"],
      quickRepliesHidden: ["NG"],
      keybindings: { save: "mod+s" },
      hiddenModels: { claude: ["opus"] },
      claudeCustomModels: ["claude-custom"],
      workingSets: [{ id: "g1", name: "旧", repos: [], convs: [], sessions: [], schedules: [] }],
      ttsVoicePool: { zundamon: { use: true } },
      ttsUserDict: "旧アカウントの辞書",
      ssmHostUsage: { host1: 3 },
      ssmHostColors: { host1: "#fff" },
      expandThinking: { claude: true },
    });
    apiMock.mockResolvedValueOnce({});
    s.setPrefsOwnerSource(() => "t2|u1");
    await s.resyncAccumulatedForIdentitySwitch();
    const after = s.getSettings();
    for (const key of [
      "quickReplies", "quickRepliesPinned", "quickRepliesHidden", "keybindings",
      "claudeCustomModels", "workingSets", "ttsVoicePool", "ttsUserDict",
      "ssmHostUsage", "ssmHostColors", "expandThinking",
    ] as const) {
      expect(s.isEmptyPref((after as any)[key])).toBe(true);
    }
    // hiddenModels defaults to {claude:["fable"]} - an initial recommendation, not an empty
    // value. Check that it lands on the default rather than on empty.
    expect(after.hiddenModels).toEqual({ claude: ["fable"] });
  });
});

describe("ui-prefs: the ACCUMULATED classification", () => {
  it("classifies which keys are protected and what counts as empty", async () => {
    const s = await freshSettings({});
    expect(s.isAccumulatedSetting("quickReplies")).toBe(true);
    expect(s.isAccumulatedSetting("keybindings")).toBe(true);
    expect(s.isAccumulatedSetting("workingSets")).toBe(true);
    // Toggles and colours cannot become empty, so they are not protected: if one is lost the
    // user can just pick it again.
    expect(s.isAccumulatedSetting("quickRepliesEnabled")).toBe(false);
    expect(s.isAccumulatedSetting("chatSize")).toBe(false);
    // 0 / false are chosen values, not "lost".
    expect([s.isEmptyPref({}), s.isEmptyPref([]), s.isEmptyPref(""), s.isEmptyPref(null)]).toEqual([true, true, true, true]);
    expect([s.isEmptyPref(0), s.isEmptyPref(false), s.isEmptyPref({ a: 1 }), s.isEmptyPref(["a"])]).toEqual([false, false, false, false]);
  });
});

// #1023 item 1: a failed save used to reach console.warn only, while the screen and the Agent
// acted on different settings from then on.
describe("ui-prefs: a save that does not land is shown", () => {
  it("goes failed on an error answer and back to synced once a save lands", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    expect(s.prefsSyncState()).toBe("synced");
    apiJSONMock.mockResolvedValueOnce({ error: { code: "http_413", message: "too large" } });
    s.setSetting("chatSize", 17);
    expect(s.prefsSyncState()).toBe("pending");
    await vi.advanceTimersByTimeAsync(1_000);
    expect(s.prefsSyncState()).toBe("failed");
    apiMock.mockResolvedValueOnce({}); // the retry reads the server copy first
    s.retryPrefsSync();
    expect(s.prefsSyncState()).toBe("failed"); // stays shown until something lands
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).toHaveBeenCalledTimes(2);
    expect(s.prefsSyncState()).toBe("synced");
  });

  it("goes failed on a thrown PUT too", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    apiJSONMock.mockRejectedValueOnce(new Error("network"));
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(s.prefsSyncState()).toBe("failed");
  });

  it("goes failed when the server copy stays unreadable with a change waiting", async () => {
    apiMock.mockResolvedValue({ error: { code: "http_502" } });
    const s = await freshSettings({});
    expect(await s.hydrateUIPrefs()).toBe(false);
    s.setSetting("chatSize", 17);
    expect(s.prefsSyncState()).toBe("pending");
    await vi.advanceTimersByTimeAsync(200_000); // every automatic hydrate retry used up
    expect(s.prefsSyncState()).toBe("failed");
    apiMock.mockResolvedValue({});
    s.retryPrefsSync(); // reads the server copy, then sends the waiting change
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    expect(s.prefsSyncState()).toBe("synced");
  });

  // Review of #1023: re-sending a failed save blind (whole-object PUT, last writer wins) wiped
  // every change another device had saved since. A refresh reads first, keeps only this tab's
  // unsaved keys over the server copy, then sends.
  it("keeps a failed change over the server copy on refresh, without wiping another device's", async () => {
    apiMock.mockResolvedValueOnce({ chatSize: 14, iconSet: "default" });
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    apiJSONMock.mockResolvedValueOnce({ error: { code: "http_502" } });
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(s.prefsSyncState()).toBe("failed");
    // Meanwhile another device saved a different key.
    apiMock.mockResolvedValueOnce({ chatSize: 14, iconSet: "seti" });
    await s.refreshUIPrefs(); // back in the foreground
    expect(s.getSettings().chatSize).toBe(17);
    expect(s.getSettings().iconSet).toBe("seti");
    await vi.advanceTimersByTimeAsync(1_000);
    const body = (apiJSONMock.mock.calls[1] as [string, string, Record<string, unknown>])[2];
    expect([body.chatSize, body.iconSet]).toEqual([17, "seti"]);
    expect(s.prefsSyncState()).toBe("synced");
  });

  // The launch dialog's re-read must not race a save of this tab: it skips (null) while one is
  // pending, so a GET answered from before the PUT cannot put the old value back.
  it("refreshUIPrefsChecked skips while a save is pending and reads once it has landed", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    const sync = await import("./settings/sync.ts");
    await s.hydrateUIPrefs();
    s.setSetting("chatSize", 17); // arms the debounced save
    apiMock.mockClear();
    expect(await sync.refreshUIPrefsChecked()).toBeNull();
    expect(apiMock).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1_000); // the PUT lands
    apiMock.mockResolvedValueOnce({ chatSize: 17, iconSet: "seti" });
    expect(await sync.refreshUIPrefsChecked()).toBe(true);
    expect(s.getSettings().chatSize).toBe(17);
    expect(s.getSettings().iconSet).toBe("seti");
  });

  // The other order: a read already running when the save is made. Its answer was taken before the
  // PUT, so once the PUT has landed (and the unsaved record with it) it would put the old value back.
  it("keeps a saved value over a read that began before the save and answers after it", async () => {
    apiMock.mockResolvedValueOnce({ chatSize: 12 });
    const s = await freshSettings({});
    const sync = await import("./settings/sync.ts");
    await s.hydrateUIPrefs();
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const read = sync.refreshUIPrefsChecked(); // no save yet, so it runs
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000); // the PUT lands while the GET is still out
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    // The held key is asked again at once, by a read that began after the landing.
    apiMock.mockResolvedValueOnce({ chatSize: 20, iconSet: "seti" });
    answer({ chatSize: 12, iconSet: "seti" }); // the server copy as it was before the PUT, plus another device's edit
    expect(await read).toBe(true);
    expect(apiMock).toHaveBeenCalledTimes(3);
    expect(s.getSettings().chatSize).toBe(20); // what another device saved after this tab's 17
    expect(s.getSettings().iconSet).toBe("seti");
  });

  // The next save is only debounced when the read answers: the other device's edit must still be
  // taken, and must be in the next PUT.
  it("takes another device's edit from a read that overlapped a save, and sends it on", async () => {
    apiMock.mockResolvedValueOnce({ chatSize: 12, iconSet: "vscode" });
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const refresh = s.refreshUIPrefs();
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000); // the first PUT lands
    s.setSetting("lineNumbers", false); // the next save waits on its debounce
    answer({ chatSize: 12, iconSet: "seti" });
    await refresh;
    expect(s.getSettings().iconSet).toBe("seti");
    expect(s.getSettings().chatSize).toBe(17);
    await vi.advanceTimersByTimeAsync(1_000);
    const body = (apiJSONMock.mock.calls[1] as [string, string, Record<string, any>])[2];
    expect(body.iconSet).toBe("seti");
    expect(body.chatSize).toBe(17);
  });

  // A save that has not landed guards nothing yet, and a previous owner's landing guards nothing.
  it("keeps a read that answers before the save has landed", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    const sync = await import("./settings/sync.ts");
    await s.hydrateUIPrefs();
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const read = sync.refreshUIPrefsChecked();
    apiJSONMock.mockImplementationOnce(() => new Promise(() => {})); // the PUT is sent and never answers
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000);
    answer({ iconSet: "seti" }); // another device's edit, before this PUT landed
    expect(await read).toBe(true);
    expect(s.getSettings().iconSet).toBe("seti");
    expect(s.getSettings().chatSize).toBe(17); // the unsaved key still stands over the server copy
  });

  // 17 was set over nothing, and the read shows that another device has set 12 since.
  it("takes a read that answers after a save that failed, and says what it did not save", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    const sync = await import("./settings/sync.ts");
    await s.hydrateUIPrefs();
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const read = sync.refreshUIPrefsChecked();
    apiJSONMock.mockResolvedValueOnce({ error: { code: "http_502" } });
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(s.prefsSyncState()).toBe("failed");
    const told: string[][] = [];
    s.subscribePrefsConflict((keys) => told.push(keys));
    answer({ chatSize: 12, iconSet: "seti" });
    expect(await read).toBe(true);
    expect(s.getSettings().iconSet).toBe("seti"); // the other device's edit is taken
    expect(s.getSettings().chatSize).toBe(12);
    expect(told).toEqual([["chatSize"]]);
    expect(s.prefsSyncState()).toBe("synced"); // nothing waits any more
  });

  it("does not let a previous owner's landed save drop the new owner's read", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    const sync = await import("./settings/sync.ts");
    let owner = "t|A";
    sync.setPrefsOwnerSource(() => owner);
    await s.hydrateUIPrefs();
    let land!: (v: unknown) => void;
    apiJSONMock.mockImplementationOnce(() => new Promise((r) => { land = r; }));
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000); // A's PUT is out
    owner = "t|B";
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const resync = sync.resyncAccumulatedForIdentitySwitch();
    land({}); // A's PUT lands after the switch
    await vi.advanceTimersByTimeAsync(0);
    answer({ chatSize: 19 });
    expect(await resync).toBe(true);
    expect(s.getSettings().chatSize).toBe(19);
  });

  it("reads the new owner's copy before saving an edit they made meanwhile", async () => {
    apiMock.mockResolvedValueOnce({ chatSize: 12 });
    const s = await freshSettings({});
    const sync = await import("./settings/sync.ts");
    let owner = "t|A";
    sync.setPrefsOwnerSource(() => owner);
    await s.hydrateUIPrefs();
    owner = "t|B";
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const resync = sync.resyncAccumulatedForIdentitySwitch();
    s.setSetting("iconSet", "seti"); // B's edit, due before B's first read answers
    apiMock.mockResolvedValueOnce({ chatSize: 19 }); // so the save reads for itself
    await vi.advanceTimersByTimeAsync(1_000);
    answer({ chatSize: 18 }); // superseded
    expect(await resync).toBe(false);
    expect(s.getSettings().chatSize).toBe(19);
    expect(s.getSettings().iconSet).toBe("seti");
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    expect(apiJSONMock.mock.calls[0][2]).toMatchObject({ chatSize: 19, iconSet: "seti" });
  });

  // A newer edit of the same key that has not been saved wins over the record of the earlier save.
  it("keeps sending a newer unsaved edit of a key whose earlier save landed during the read", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const refresh = s.refreshUIPrefs();
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000); // 17 lands
    apiJSONMock.mockResolvedValueOnce({ error: { code: "http_502" } });
    s.setSetting("chatSize", 19);
    await vi.advanceTimersByTimeAsync(1_000); // 19 fails
    expect(s.prefsSyncState()).toBe("failed");
    answer({ chatSize: 12 });
    await refresh;
    expect(s.getSettings().chatSize).toBe(19);
    apiMock.mockResolvedValueOnce({ chatSize: 17 }); // that read began before the failure: read again
    await vi.advanceTimersByTimeAsync(1_000); // sent again
    expect(apiJSONMock).toHaveBeenCalledTimes(3);
    expect((apiJSONMock.mock.calls[2] as [string, string, Record<string, any>])[2].chatSize).toBe(19);
    expect(s.prefsSyncState()).toBe("synced");
  });

  it("holds a launch-defaults edit that landed during the read, and reads again", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    const sync = await import("./settings/sync.ts");
    await s.hydrateUIPrefs();
    const server = s.getSettings().agentLaunchDefaults;
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const read = sync.refreshUIPrefsChecked();
    s.setSetting("agentLaunchDefaults", { ...server, codex: { ...server.codex, model: "gpt-6-sol" } });
    await vi.advanceTimersByTimeAsync(1_000); // lands
    // The map as it was before the PUT; the second read, begun after it, shows the saved one.
    apiMock.mockResolvedValueOnce({ agentLaunchDefaults: { ...server, codex: { ...server.codex, model: "gpt-6-sol" } } });
    answer({ agentLaunchDefaults: server });
    expect(await read).toBe(true);
    expect(apiMock).toHaveBeenCalledTimes(3);
    expect(s.getSettings().agentLaunchDefaults.codex.model).toBe("gpt-6-sol");
  });

  // Two devices saved while a read was out: the held key is read again before the next whole-object
  // PUT, so this tab's old value does not overwrite the newer one.
  it("reads a held key again before the next save can overwrite a newer value", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    let answer!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answer = r; }));
    const refresh = s.refreshUIPrefs();
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(1_000); // 17 lands
    s.setSetting("lineNumbers", false); // the next save waits on its debounce
    apiMock.mockResolvedValueOnce({ chatSize: 19 }); // the second read: another device saved 19 after 17
    answer({ chatSize: 19 }); // the first read also saw 19, but cannot tell it is newer than 17
    await refresh;
    expect(s.getSettings().chatSize).toBe(19);
    await vi.advanceTimersByTimeAsync(1_000);
    const body = (apiJSONMock.mock.calls[1] as [string, string, Record<string, any>])[2];
    expect(body.chatSize).toBe(19);
    expect(body.lineNumbers).toBe(false);
  });

  // Review of #1023, round 2: agentLaunchDefaults is merged apart from the loop, and took the
  // server's map over an unsaved local edit.
  it("keeps an unsaved launch-defaults edit over the server copy on refresh", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    const server = s.getSettings().agentLaunchDefaults;
    const edited = { ...server, codex: { ...server.codex, model: "gpt-6-sol" } };
    apiJSONMock.mockResolvedValueOnce({ error: { code: "http_502" } });
    s.setSetting("agentLaunchDefaults", edited);
    await vi.advanceTimersByTimeAsync(1_000);
    apiMock.mockResolvedValueOnce({ agentLaunchDefaults: server });
    await s.refreshUIPrefs();
    expect(s.getSettings().agentLaunchDefaults.codex.model).toBe("gpt-6-sol");
    await vi.advanceTimersByTimeAsync(1_000);
    const body = (apiJSONMock.mock.calls[1] as [string, string, Record<string, any>])[2];
    expect(body.agentLaunchDefaults.codex.model).toBe("gpt-6-sol");
  });

  it("sends one save at a time, and lets only the newest speak for the state", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    let landFirst!: (v: unknown) => void;
    apiJSONMock
      .mockImplementationOnce(() => new Promise((r) => { landFirst = r; })) // slow, lands last
      .mockResolvedValueOnce({ error: { code: "http_413" } });
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(700);
    s.setSetting("chatSize", 18);
    await vi.advanceTimersByTimeAsync(700);
    expect(apiJSONMock).toHaveBeenCalledTimes(1); // 18 names the value it replaces, so 17 lands first
    expect(s.prefsSyncState()).toBe("pending");
    landFirst({});
    await vi.advanceTimersByTimeAsync(0);
    expect(apiJSONMock).toHaveBeenCalledTimes(2);
    expect(s.prefsSyncState()).toBe("failed"); // the older save carried 17, not 18
  });

  it("does not go failed when an older save errors and the newest one lands", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    let errFirst!: (v: unknown) => void;
    apiJSONMock
      .mockImplementationOnce(() => new Promise((r) => { errFirst = r; }))
      .mockResolvedValueOnce({});
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(700);
    s.setSetting("chatSize", 18);
    await vi.advanceTimersByTimeAsync(700);
    apiMock.mockResolvedValueOnce({}); // nothing said whether 17 was stored
    errFirst({ error: { code: "http_502" } });
    await vi.advanceTimersByTimeAsync(0);
    expect(s.prefsSyncState()).toBe("synced"); // 18, the newest, is on the server
  });

  it("ignores the previous owner's save answering after an identity switch", async () => {
    apiMock.mockResolvedValueOnce({});
    const s = await freshSettings({});
    await s.hydrateUIPrefs();
    let fail!: (e: unknown) => void;
    apiJSONMock.mockImplementationOnce(() => new Promise((_, rej) => { fail = rej; }));
    s.setSetting("chatSize", 17);
    await vi.advanceTimersByTimeAsync(700);
    apiMock.mockResolvedValueOnce({});
    s.setPrefsOwnerSource(() => "t2|u1");
    await s.resyncAccumulatedForIdentitySwitch();
    fail(new Error("network"));
    await vi.advanceTimersByTimeAsync(0);
    expect(s.prefsSyncState()).toBe("synced");
  });
});

// #1023 item 1: the local copy records whose server copy it was merged with. A key the server
// has never held may be pushed back only for that owner — on a first boot the identity-switch
// resync does not run, so without the record a previous account's localStorage could be PUT to
// a new account (#972 tried the push without it and reverted).
describe("ui-prefs: the owner of the local copy", () => {
  const OWNER_KEY = "af-display-settings-owner";
  const hidden = { claude: ["fable", "opus"] };

  it("pushes back a key the server never held, for the recorded owner", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ hiddenModels: hidden });
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({ chatSize: 14 }); // no hiddenModels key at all
    await s.hydrateUIPrefs();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    expect((apiJSONMock.mock.calls[0] as [string, string, Record<string, unknown>])[2].hiddenModels).toEqual(hidden);
  });

  it("drops another owner's accumulated data at the first hydrate and sends nothing of it", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ hiddenModels: hidden, workingSets: [{ id: "g1", name: "旧", repos: [], convs: [], sessions: [], schedules: [] }] });
    s.setPrefsOwnerSource(() => "t1|u2");
    apiMock.mockResolvedValueOnce({ workingSets: [] }); // empty on the server: the old self-heal path
    await s.hydrateUIPrefs();
    expect(s.getSettings().workingSets).toEqual([]);
    expect(s.getSettings().hiddenModels).toEqual({ claude: ["fable"] });
    await vi.advanceTimersByTimeAsync(1_000);
    for (const call of apiJSONMock.mock.calls as [string, string, Record<string, unknown>][]) {
      expect(call[2].workingSets).toEqual([]);
      expect(call[2].hiddenModels).toEqual({ claude: ["fable"] });
    }
    expect(localStorage.getItem(OWNER_KEY)).toBe("t1|u2");
  });

  // ADR 0110: the Agent reads a missing sessionSearch as ON. A server copy that lost the key (an
  // old tab's whole-body PUT) must not leave this device showing OFF while the Agent searches.
  it("pushes a lost Agent-defaulted OFF back for the recorded owner", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ sessionSearch: false });
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({ chatSize: 14 }); // the key is gone from the server
    await s.hydrateUIPrefs();
    expect(s.getSettings().sessionSearch).toBe(false);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    expect((apiJSONMock.mock.calls[0] as [string, string, Record<string, unknown>])[2].sessionSearch).toBe(false);
  });

  it("takes the Agent's default for an Agent-defaulted key another owner left OFF", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ sessionSearch: false });
    s.setPrefsOwnerSource(() => "t1|u2");
    apiMock.mockResolvedValueOnce({ chatSize: 14 });
    await s.hydrateUIPrefs();
    expect(s.getSettings().sessionSearch).toBe(true);
  });

  it("adopts a server OFF and an unchanged server ON for an Agent-defaulted key", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({});
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({ sessionSearch: false });
    await s.hydrateUIPrefs();
    expect(s.getSettings().sessionSearch).toBe(false);
    apiMock.mockResolvedValueOnce({ sessionSearch: true });
    await s.hydrateUIPrefs();
    expect(s.getSettings().sessionSearch).toBe(true);
  });

  // ADR 0108: the Agent reads a missing agentMemory as OFF. One account's ON must not survive into
  // another account whose server copy lacks the key, or the next save of anything would switch
  // AF memory on there.
  it("turns AF memory off when another owner left it on and the server lacks the key", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ agentMemory: true });
    s.setPrefsOwnerSource(() => "t1|u2");
    apiMock.mockResolvedValueOnce({ chatSize: 14 });
    await s.hydrateUIPrefs();
    expect(s.getSettings().agentMemory).toBe(false);
    s.setSetting("chatSize", 15);
    await vi.advanceTimersByTimeAsync(1_000);
    for (const call of apiJSONMock.mock.calls as [string, string, Record<string, unknown>][]) {
      expect(call[2].agentMemory).not.toBe(true);
    }
  });

  it("pushes the recorded owner's AF memory ON back when the server lost the key", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ agentMemory: true });
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({ chatSize: 14 });
    await s.hydrateUIPrefs();
    expect(s.getSettings().agentMemory).toBe(true);
    await vi.advanceTimersByTimeAsync(1_000);
    expect((apiJSONMock.mock.calls[0] as [string, string, Record<string, unknown>])[2].agentMemory).toBe(true);
  });

  it("reads AF memory as on only for a boolean true, from the server and from storage", async () => {
    const s = await freshSettings({ agentMemory: "true" as unknown as boolean });
    expect(s.getSettings().agentMemory).toBe(false);
    localStorage.setItem(OWNER_KEY, "t1|u1");
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({ agentMemory: "false" });
    await s.hydrateUIPrefs();
    expect(s.getSettings().agentMemory).toBe(false);
    apiMock.mockResolvedValueOnce({ agentMemory: 1 });
    await s.hydrateUIPrefs();
    expect(s.getSettings().agentMemory).toBe(false);
    apiMock.mockResolvedValueOnce({ agentMemory: true });
    await s.hydrateUIPrefs();
    expect(s.getSettings().agentMemory).toBe(true);
  });

  // #2535: the Agent reads a missing museContributorMode as OFF, and on, Meta may use the
  // conversations. One account's ON must not survive into another account whose server copy lacks
  // the key, where the next save of anything would switch it on.
  it("turns Muse contributor mode off when another owner left it on and the server lacks the key", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ museContributorMode: true });
    s.setPrefsOwnerSource(() => "t1|u2");
    apiMock.mockResolvedValueOnce({ chatSize: 14 });
    await s.hydrateUIPrefs();
    expect(s.getSettings().museContributorMode).toBe(false);
    s.setSetting("chatSize", 15);
    await vi.advanceTimersByTimeAsync(1_000);
    for (const call of apiJSONMock.mock.calls as [string, string, Record<string, unknown>][]) {
      expect(call[2].museContributorMode).not.toBe(true);
    }
  });

  it("reads Muse contributor mode as on only for a boolean true, from the server and from storage", async () => {
    const s = await freshSettings({ museContributorMode: "true" as unknown as boolean });
    expect(s.getSettings().museContributorMode).toBe(false);
    localStorage.setItem(OWNER_KEY, "t1|u1");
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({ museContributorMode: 1 });
    await s.hydrateUIPrefs();
    expect(s.getSettings().museContributorMode).toBe(false);
    apiMock.mockResolvedValueOnce({ museContributorMode: true });
    await s.hydrateUIPrefs();
    expect(s.getSettings().museContributorMode).toBe(true);
  });

  // #4560: the Agent reads anything but a boolean false as ON; the Console must show the same.
  it("reads the Go cache auto-trim as off only for a boolean false, from the server and from storage", async () => {
    const s = await freshSettings({ goCacheAutoTrim: 0 as unknown as boolean });
    expect(s.getSettings().goCacheAutoTrim).toBe(true);
    localStorage.setItem(OWNER_KEY, "t1|u1");
    s.setPrefsOwnerSource(() => "t1|u1");
    for (const junk of [0, null, ""]) {
      apiMock.mockResolvedValueOnce({ goCacheAutoTrim: junk });
      await s.hydrateUIPrefs();
      expect(s.getSettings().goCacheAutoTrim).toBe(true);
    }
    apiMock.mockResolvedValueOnce({ goCacheAutoTrim: false });
    await s.hydrateUIPrefs();
    expect(s.getSettings().goCacheAutoTrim).toBe(false);
  });

  it("does not push a never-held key while the owner is unknown", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({ hiddenModels: hidden });
    s.setPrefsOwnerSource(() => ""); // whoami has not answered yet
    apiMock.mockResolvedValueOnce({});
    await s.hydrateUIPrefs();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).not.toHaveBeenCalled();
    expect(s.getSettings().hiddenModels).toEqual(hidden); // kept locally, just not sent
    expect(localStorage.getItem(OWNER_KEY)).toBe("t1|u1");
  });

  // Review of #1023: adopting an unrecorded copy and recording this owner over it made the
  // SECOND boot push it as this account's.
  it("treats an unrecorded copy as another owner's, so no later boot pushes it", async () => {
    const s = await freshSettings({ hiddenModels: hidden });
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({});
    await s.hydrateUIPrefs();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).not.toHaveBeenCalled();
    expect(s.getSettings().hiddenModels).toEqual({ claude: ["fable"] });
    expect(localStorage.getItem(OWNER_KEY)).toBe("t1|u1"); // recorded from now on

    const again = await freshSettings(JSON.parse(localStorage.getItem("af-display-settings")!));
    again.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({});
    await again.hydrateUIPrefs();
    await vi.advanceTimersByTimeAsync(1_000);
    expect(apiJSONMock).not.toHaveBeenCalled();
  });

  // Review of #1023, round 2: with no record, only never-held keys are dropped; the empty-server
  // self-heal keeps working as before the record existed.
  it("keeps the empty-server self-heal for an unrecorded copy", async () => {
    const sets = [{ id: "g1", name: "自分のグループ", repos: [], convs: [], sessions: [], schedules: [] }];
    const s = await freshSettings({ workingSets: sets });
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({ workingSets: [] });
    await s.hydrateUIPrefs();
    expect(s.getSettings().workingSets).toEqual(sets);
    await vi.advanceTimersByTimeAsync(1_000);
    expect((apiJSONMock.mock.calls[0] as [string, string, Record<string, unknown>])[2].workingSets).toEqual(sets);
  });

  // Review of #1023, round 2: a refresh with nothing to merge moved the record to this tab while
  // the shared copy still held another tenant's tab's values.
  it("writes the copy along with the record on a hydrate that changes nothing", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({});
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({});
    await s.hydrateUIPrefs();
    // Another tab, on t2, writes its own values into the shared copy and records itself.
    localStorage.setItem("af-display-settings", JSON.stringify({ ...s.getSettings(), hiddenModels: hidden }));
    localStorage.setItem(OWNER_KEY, "t2|u1");
    apiMock.mockResolvedValueOnce({});
    await s.refreshUIPrefs(); // this tab (t1) refreshes; nothing differs from its own state
    expect(localStorage.getItem(OWNER_KEY)).toBe("t1|u1");
    expect(JSON.parse(localStorage.getItem("af-display-settings")!).hiddenModels).toEqual({ claude: ["fable"] });
  });

  // Review of #1023, round 3: a hydrate asked before an identity switch answered after the
  // switch's resync and was merged — and could be sent — as the new owner's settings.
  it("drops a hydrate answer asked as the previous owner", async () => {
    let who = "t1|u1";
    localStorage.setItem(OWNER_KEY, who);
    const s = await freshSettings({});
    s.setPrefsOwnerSource(() => who);
    apiMock.mockResolvedValueOnce({});
    await s.hydrateUIPrefs();
    let answerOld!: (v: unknown) => void;
    apiMock.mockImplementationOnce(() => new Promise((r) => { answerOld = r; }));
    const late = s.refreshUIPrefs(); // asked as t1
    who = "t2|u1";
    apiMock.mockResolvedValueOnce({});
    await s.resyncAccumulatedForIdentitySwitch(); // t2's own (empty) copy lands first
    answerOld({ workingSets: [{ id: "g1", name: "t1 のグループ", repos: [], convs: [], sessions: [], schedules: [] }], hiddenModels: hidden });
    await late;
    expect(s.getSettings().workingSets).toEqual([]);
    await vi.advanceTimersByTimeAsync(1_000);
    for (const call of apiJSONMock.mock.calls as [string, string, Record<string, unknown>][]) {
      expect(call[2].workingSets).toEqual([]);
    }
  });

  // Review of #1023, round 3: a no-op hydrate rewrote the shared copy even when it was already
  // recorded as this owner's, losing another same-owner tab's newer unsaved edit.
  it("leaves a copy already recorded as this owner's alone on a no-op hydrate", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({});
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({});
    await s.hydrateUIPrefs();
    // Another tab of the same owner edits (its save failed; the edit lives in the copy only).
    localStorage.setItem("af-display-settings", JSON.stringify({ ...s.getSettings(), hiddenModels: hidden }));
    apiMock.mockResolvedValueOnce({});
    await s.refreshUIPrefs();
    expect(JSON.parse(localStorage.getItem("af-display-settings")!).hiddenModels).toEqual(hidden);
  });

  // Review of #1023: localStorage is shared by tabs on different tenants; a write must move the
  // record to the writer, or another tenant's tab vouches for it at its next boot.
  it("moves the record to whichever owner last wrote the shared copy", async () => {
    localStorage.setItem(OWNER_KEY, "t1|u1");
    const s = await freshSettings({});
    s.setPrefsOwnerSource(() => "t1|u1");
    apiMock.mockResolvedValueOnce({});
    await s.hydrateUIPrefs();
    localStorage.setItem(OWNER_KEY, "t2|u1"); // another tab, on t2, hydrated since
    s.setSetting("hiddenModels", hidden); // this tab (t1) writes the shared copy
    expect(localStorage.getItem(OWNER_KEY)).toBe("t1|u1");
  });
});

// The Agent stores the blob verbatim and reads a null value as an absent key, so a null the
// server hands back has to mean "nothing stored" here too. Taken as a value it replaced local
// maps with null, and agentLaunchDefaults' legacy-row branch dereferenced it and threw.
describe("ui-prefs: a null server value is read as a missing key", () => {
  const OWNER_KEY = "af-display-settings-owner";

  async function hydrateWith(server: Record<string, unknown>, local: Record<string, unknown>, owner: string) {
    localStorage.clear();
    if (owner) localStorage.setItem(OWNER_KEY, owner);
    const s = await freshSettings(local);
    s.setPrefsOwnerSource(() => owner);
    apiJSONMock.mockClear();
    apiMock.mockResolvedValueOnce(structuredClone(server));
    let ok: unknown;
    try {
      ok = await s.hydrateUIPrefs();
    } catch (e) {
      ok = { threw: String(e) };
    }
    await vi.advanceTimersByTimeAsync(1_000);
    return {
      ok,
      state: s.getSettings(),
      stored: localStorage.getItem(SETTINGS_KEY),
      // A null left in place reads as absent to everyone.
      puts: apiJSONMock.mock.calls.map((c) => Object.fromEntries(Object.entries(c[2]).filter(([, v]) => v !== null))),
    };
  }

  it("migrates from defaultModel when agentLaunchDefaults is null, keeping the other keys", async () => {
    const r = await hydrateWith({ agentLaunchDefaults: null, defaultModel: "opus", chatSize: 17, quickReplies: learned }, {}, "");
    expect(r.ok).toBe(true);
    expect(r.state.agentLaunchDefaults.claude.model).toBe("opus");
    expect(r.state.chatSize).toBe(17);
    expect(r.state.quickReplies).toEqual(learned);
  });

  // Every key at once, against the same server with the keys left out: identical in result,
  // stored copy and saves, for a fresh device and one holding its own values, owner known or not.
  it("behaves for every key exactly as if the server did not hold it", async () => {
    const s0 = await freshSettings({});
    const keys = Object.keys(s0.settingsDefaults());
    const nulls = Object.fromEntries(keys.map((k) => [k, null]));
    const locals = [{}, { quickReplies: learned, iconSet: "seti", chatSize: 18, hiddenModels: { claude: ["opus"] } }];
    for (const local of locals) {
      for (const owner of ["t|u", ""]) {
        const asNull = await hydrateWith(nulls, local, owner);
        const asMissing = await hydrateWith({}, local, owner);
        expect(asNull, `local ${JSON.stringify(local)}, owner "${owner}"`).toEqual(asMissing);
        for (const k of keys) expect((asNull.state as any)[k], k).not.toBeNull();
      }
    }
  });
});
