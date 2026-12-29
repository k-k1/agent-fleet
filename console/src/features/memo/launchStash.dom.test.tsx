// "Start with this" on a memo (#3289): the launch seed carries the memo's text and files, the
// dialog opens on the memo's repository when this workspace has it, and the memo goes away
// only once a session was launched from it.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

const deleteMock = vi.fn(async (_id: string) => new Response(null, { status: 204 }));
const createMock = vi.fn(async (_input: unknown): Promise<unknown> => ({ id: "stashed" }));
const pasteMock = vi.fn(
  async (f: File, _opts?: { hold?: boolean; tenant?: string; user?: string }): Promise<{ status: number; path?: string; name?: string }> => ({
    status: 201,
    path: "/m/paste-1-" + f.name,
    name: "paste-1-" + f.name,
  }),
);
// POST api/memos/images/hold: (names, tenant, release).
type HoldOpts = { keepalive?: boolean; signal?: AbortSignal };
const holdMock = vi.fn(
  async (_names: string[], _tenant: string, _release?: boolean, _opts?: HoldOpts): Promise<Response> => new Response(null, { status: 204 }),
);
// The X-AF-Tenant each memoCreate pinned, "" for none (the request then follows the picker).
let createdIn: string[] = [];
// A plain rejection from the release, not through holdMock: a vi.fn's spy handles every promise
// it returns, so one that the code under test left unhandled would never be reported.
let holdFails = false;
// The tenant picker's selection.
let tenant = "";
// The signed-in user this tab knows, and the one each memoCreate pinned.
let user = "";
let createdAs: string[] = [];
// The tenant each memo-list read and stored-file read was pinned to, and what happens during it.
let listedIn: string[] = [];
let fetchedIn: string[] = [];
let onList = () => {};
let onFetch = () => {};
vi.mock("../../core/api/client.ts", () => ({
  apiJSON: async () => ({}),
  getTenant: () => tenant,
  getUser: () => user,
  api: async () => ({}),
  isTransientErr: () => false,
  memoDelete: (id: string) => deleteMock(id),
  memoCreate: (input: unknown, t?: string, u?: string) => {
    createdIn.push(t ?? "");
    createdAs.push(u ?? "");
    return createMock(input);
  },
  memoPasteImage: (f: File, opts?: { hold?: boolean; tenant?: string; user?: string }) => pasteMock(f, opts),
  memoImageHold: (names: string[], t: string, release?: boolean, opts?: HoldOpts) => {
    const res = holdMock(names, t, release, opts);
    return holdFails ? Promise.reject(new Error("offline")) : res;
  },
  memoList: async (t?: string) => {
    listedIn.push(t ?? "");
    onList();
    return listed;
  },
  memoImageURL: (name: string) => `api/memos/images/${name}`,
  // A plain object, not a Response: undici's Response cannot read jsdom's Blob.
  raw: async (url: string, opts?: { headers?: Record<string, string> }) => {
    fetchedIn.push(opts?.headers?.["X-AF-Tenant"] ?? "");
    onFetch();
    const b = served[url.split("/").pop() || ""];
    return b === undefined ? { ok: false } : { ok: true, blob: async () => new Blob([b]) };
  },
}));
// GET api/memos/images/<name>: the stored memo files (absent = 404).
let served: Record<string, string> = {};
// GET api/memos: what the queue holds on the server.
let listed: unknown[] = [];

const { startFromMemo, canStartFromMemo, toastDraftStash } = await import("./launchStash.ts");
const { useTenantStore } = await import("../../core/store/tenant.ts");
const { isMemoImageName, memoAttachmentLabel } = await import("./attachName.ts");
const { useLaunchSeed, useLaunchTarget, useReposStore } = await import("../repos/store.ts");
const { useSessionsStore } = await import("../sessions/store.ts");
const { useMemoStore } = await import("./store.ts");
const { readLaunchPrompt, launchAttachKey } = await import("../repos/launchDraft.ts");
const { readAttachDraft, writeAttachDraft, resetAttachDraftDB } = await import("../../lib/attachDraft.ts");
const { pendingMemoUploads, stashLaunchDraft, STASH_RELEASE_RETRY_MS, STASH_RELEASE_TIMEOUT_MS, STASH_TENANT_WAIT_MS } =
  await import("./launchStash.ts");
const { registerToastSink } = await import("../../ui/toast.ts");
const { t: tr } = await import("../../lib/i18n/index.ts");
import type { Memo } from "../../types/memo.ts";

const memo = (over: Partial<Memo> = {}): Memo => ({
  id: "m1",
  repo: "app",
  category: "",
  kind: "text",
  body: "本文",
  refPath: "",
  attachments: [{ path: "/x/paste-1.png", name: "paste-1.png" }],
  position: 0,
  createdAt: "",
  sentAt: "",
  ...over,
});

// Runs fn while the n-th attachment-draft get is in flight (after it was issued, before its
// result is delivered), as a person typing during that wait would.
function onGet(n: number, fn: () => void): () => void {
  const orig = IDBObjectStore.prototype.get;
  let calls = 0;
  IDBObjectStore.prototype.get = function (this: IDBObjectStore, q: IDBValidKey | IDBKeyRange) {
    const req = orig.call(this, q);
    if (++calls === n) fn();
    return req;
  };
  return () => void (IDBObjectStore.prototype.get = orig);
}

beforeEach(() => {
  localStorage.clear();
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  deleteMock.mockClear();
  createMock.mockClear();
  pasteMock.mockClear();
  holdMock.mockClear();
  holdFails = false;
  createdIn = [];
  createdAs = [];
  tenant = "";
  user = "";
  listedIn = [];
  fetchedIn = [];
  onList = () => {};
  onFetch = () => {};
  useTenantStore.setState({ tenant: "", resolved: true }); // no tenants at all (dev)
  listed = [];
  served = {};
  useLaunchSeed.getState().clear();
  useLaunchTarget.getState().clear();
  useReposStore.setState({ repos: [{ name: "app", path: "/home/dev/repos/app" }] });
});

describe("startFromMemo", () => {
  it("seeds text and files and opens the memo's repository directly", async () => {
    const tick = useSessionsStore.getState().startTick;
    await startFromMemo(memo());
    const seed = useLaunchSeed.getState();
    expect(seed.prompt).toBe("本文");
    expect(seed.attachments).toEqual([{ path: "/x/paste-1.png", name: "paste-1.png" }]);
    expect(useLaunchTarget.getState().target?.name).toBe("app");
    expect(useSessionsStore.getState().startTick).toBe(tick); // not the hub
    expect(seed.memoId).toBe("m1");
    expect(createMock).not.toHaveBeenCalled(); // no stored draft, nothing to set aside
  });

  // The memo's text outranks the dialog's stored draft, so that draft would be overwritten
  // (and its files mixed into the memo's) without this.
  it("saves the repository's stored draft to a memo before opening over it", async () => {
    localStorage.setItem("af.launch-prompt.app", "書きかけ");
    await writeAttachDraft(launchAttachKey("app"), [
      { name: "a.log", type: "text/plain", image: false, path: "", file: new File(["A"], "a.log", { type: "text/plain" }) },
    ]);
    const r = await startFromMemo(memo());
    expect(r).toEqual({ ok: true, saved: true });
    expect(pasteMock.mock.calls.map(([f]) => f.name)).toEqual(["a.log"]);
    expect(createMock).toHaveBeenCalledWith({ kind: "text", repo: "app", body: "書きかけ", attachments: [{ path: "/m/paste-1-a.log", name: "paste-1-a.log" }] });
    expect(readLaunchPrompt("app")).toBe("");
    expect(await readAttachDraft(launchAttachKey("app"))).toEqual([]);
    expect(useLaunchTarget.getState().target?.name).toBe("app");
  });

  // The dialog's draft is saved per working copy on purpose, and its memo goes back to that
  // same working copy: a worktree's draft is not filed under the base repository.
  it("keeps a worktree's draft under the worktree's own name", async () => {
    useReposStore.setState({ repos: [{ name: "app@one", path: "/home/dev/repos/app@one", worktree: true, parent: "app" } as never] });
    localStorage.setItem("af.launch-prompt.app@one", "書きかけ");
    const r = await startFromMemo(memo({ repo: "app@one" }));
    expect(r).toEqual({ ok: true, saved: true });
    expect(createMock).toHaveBeenCalledWith({ kind: "text", repo: "app@one", body: "書きかけ" });
    expect(readLaunchPrompt("app@one")).toBe("");
    expect(useLaunchTarget.getState().target?.name).toBe("app@one");
  });

  it("opens nothing and keeps the stored draft when it cannot be saved", async () => {
    localStorage.setItem("af.launch-prompt.app", "書きかけ");
    createMock.mockResolvedValueOnce({ error: { code: "x" } });
    const r = await startFromMemo(memo());
    expect(r.ok).toBe(false);
    expect(readLaunchPrompt("app")).toBe("書きかけ");
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(useLaunchSeed.getState().prompt).toBe("");
  });

  it("falls back to the hub when the repository is unknown or unset", async () => {
    for (const repo of ["gone", ""]) {
      useLaunchTarget.getState().clear();
      const tick = useSessionsStore.getState().startTick;
      await startFromMemo(memo({ repo }));
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(useSessionsStore.getState().startTick).toBe(tick + 1);
    }
  });

  it("deletes the memo only after a launch, and a cancelled dialog drops the hook", async () => {
    await startFromMemo(memo());
    expect(deleteMock).not.toHaveBeenCalled();
    const bumps = useMemoStore.getState().tick;
    useLaunchSeed.getState().onLaunched?.("s1");
    await vi.waitFor(() => expect(useMemoStore.getState().tick).toBe(bumps + 1));
    expect(deleteMock).toHaveBeenCalledWith("m1");

    deleteMock.mockClear();
    await startFromMemo(memo({ id: "m2" }));
    useLaunchSeed.getState().clear(); // the dialog closed without launching
    expect(useLaunchSeed.getState().onLaunched).toBeNull();
    expect(useLaunchSeed.getState().attachments).toEqual([]);
    expect(useLaunchSeed.getState().memoId).toBe("");
  });
});

// Findings from the review of #3293.
describe("races and failures", () => {
  // Reading while the closed dialog's write is still reading bytes would miss the file, and
  // the clear after it would cancel that write too: the file would be in neither draft.
  it("waits for an in-flight attachment write before taking the draft over", async () => {
    let give!: () => void;
    const slow = new File(["SLOW"], "slow.log", { type: "text/plain" });
    const gate = new Promise<void>((r) => (give = r));
    slow.arrayBuffer = async () => {
      await gate;
      return new TextEncoder().encode("SLOW").buffer as ArrayBuffer;
    };
    void writeAttachDraft(launchAttachKey("app"), [{ name: "slow.log", type: "text/plain", image: false, path: "", file: slow }]);
    const p = startFromMemo(memo());
    await new Promise((r) => setTimeout(r, 10));
    give();
    expect(await p).toEqual({ ok: true, saved: true });
    expect(pasteMock.mock.calls.map(([f]) => f.name)).toEqual(["slow.log"]);
  });

  it("keeps a stash's uploads out of the image GC until its memo can be listed", async () => {
    expect(await stashLaunchDraft("app", "x", [new File(["A"], "b.log")])).toEqual({ ok: true });
    expect(pendingMemoUploads()).toContain("paste-1-b.log");
  });

  // Backing out to the hub and picking the same repo again, or cancelling and restoring the
  // same memo, leaves an untouched copy of the memo as the draft: clear it, do not save it as
  // another memo. Edited, it is the person's work and is kept (review of #3293).
  it("clears an untouched copy of the memo instead of saving a duplicate", async () => {
    localStorage.setItem("af.launch-prompt.app", "本文");
    await writeAttachDraft(launchAttachKey("app"), [
      { name: "paste-1.png", type: "image/png", image: true, path: "", file: new File(["I"], "paste-1.png", { type: "image/png" }) },
    ]);
    served = { "paste-1.png": "I" };
    expect(await startFromMemo(memo())).toEqual({ ok: true });
    expect(createMock).not.toHaveBeenCalled();
    expect(readLaunchPrompt("app")).toBe("");
    expect(await readAttachDraft(launchAttachKey("app"))).toEqual([]);
    // The seed carries the memo in full: the dialog refills from it, not from a draft.
    expect(useLaunchSeed.getState().prompt).toBe("本文");
    expect(useLaunchSeed.getState().attachments).toHaveLength(1);
  });

  // Restoring memo C over an untouched copy of memo A (restored earlier, then cancelled).
  it("clears an untouched copy of another memo still in the queue", async () => {
    listed = [memo({ id: "mA", body: "Aの本文", attachments: [] })];
    localStorage.setItem("af.launch-prompt.app", "Aの本文");
    expect(await startFromMemo(memo())).toEqual({ ok: true });
    expect(createMock).not.toHaveBeenCalled();
    expect(readLaunchPrompt("app")).toBe("");
  });

  // Review round 3: a name is not the content. A newer log under the same name, or a memo
  // whose stored file is gone, leaves the draft as the only copy of those bytes.
  it("keeps a same-named file with different bytes as a memo", async () => {
    served = { "paste-1.png": "OLD" };
    localStorage.setItem("af.launch-prompt.app", "本文");
    await writeAttachDraft(launchAttachKey("app"), [
      { name: "paste-1.png", type: "image/png", image: true, path: "", file: new File(["NEW"], "paste-1.png", { type: "image/png" }) },
    ]);
    expect(await startFromMemo(memo())).toEqual({ ok: true, saved: true });
    expect(await pasteMock.mock.calls[0][0].text()).toBe("NEW");
  });

  it("keeps the draft's file as a memo when the memo's stored copy is gone", async () => {
    localStorage.setItem("af.launch-prompt.app", "本文");
    await writeAttachDraft(launchAttachKey("app"), [
      { name: "paste-1.png", type: "image/png", image: true, path: "", file: new File(["I"], "paste-1.png", { type: "image/png" }) },
    ]);
    expect(await startFromMemo(memo())).toEqual({ ok: true, saved: true });
  });

  // Review round 3: the person rewrote the draft while the save was on the wire (hub
  // cancelled, dialog reopened). The newer draft must survive the old save finishing.
  it("leaves a draft that changed during the save, and opens nothing over it", async () => {
    localStorage.setItem("af.launch-prompt.app", "古い下書き");
    let finish!: () => void;
    createMock.mockImplementationOnce(() => new Promise((r) => (finish = () => r({ id: "old" }))));
    const p = startFromMemo(memo());
    await vi.waitFor(() => expect(createMock).toHaveBeenCalled());
    localStorage.setItem("af.launch-prompt.app", "新しい下書き B");
    finish();
    expect(await p).toEqual({ ok: false, reason: "changed" });
    expect(readLaunchPrompt("app")).toBe("新しい下書き B");
    expect(useLaunchTarget.getState().target).toBeNull();
  });

  // The last read is an IndexedDB get, a real wait: text read before it and kept would let a
  // draft rewritten during it pass the compare and be cleared (review of #3293).
  it("leaves a text rewritten while the final snapshot is read", async () => {
    localStorage.setItem("af.launch-prompt.app", "古い下書き");
    const undo = onGet(2, () => localStorage.setItem("af.launch-prompt.app", "新しい下書き B"));
    try {
      expect(await startFromMemo(memo())).toEqual({ ok: false, reason: "changed" });
    } finally {
      undo();
    }
    expect(readLaunchPrompt("app")).toBe("新しい下書き B");
    expect(useLaunchTarget.getState().target).toBeNull();
  });

  it("leaves a file attached while the final snapshot is read", async () => {
    localStorage.setItem("af.launch-prompt.app", "古い下書き");
    let give!: () => void;
    const gate = new Promise<void>((r) => (give = r));
    const late = new File(["LATE"], "late.log", { type: "text/plain" });
    late.arrayBuffer = async () => {
      await gate;
      return new TextEncoder().encode("LATE").buffer as ArrayBuffer;
    };
    const undo = onGet(2, () => {
      void writeAttachDraft(launchAttachKey("app"), [{ name: "late.log", type: "text/plain", image: false, path: "", file: late }]);
      setTimeout(give, 10);
    });
    try {
      expect(await startFromMemo(memo())).toEqual({ ok: false, reason: "changed" });
    } finally {
      undo();
    }
    expect(readLaunchPrompt("app")).toBe("古い下書き");
    const left = await readAttachDraft(launchAttachKey("app"));
    expect(left.map((r) => [r.name, new TextDecoder().decode(r.bytes)])).toEqual([["late.log", "LATE"]]);
    expect(useLaunchTarget.getState().target).toBeNull();
  });

  it("keeps an edited copy as a memo", async () => {
    localStorage.setItem("af.launch-prompt.app", "本文（追記）");
    expect(await startFromMemo(memo())).toEqual({ ok: true, saved: true });
    expect(createMock).toHaveBeenCalledWith({ kind: "text", repo: "app", body: "本文（追記）" });
  });

  it("keeps a copy whose files changed as a memo", async () => {
    localStorage.setItem("af.launch-prompt.app", "本文");
    expect(await startFromMemo(memo())).toEqual({ ok: true, saved: true }); // the image was removed
  });

  it("keeps a copy whose file was swapped for another as a memo", async () => {
    localStorage.setItem("af.launch-prompt.app", "本文");
    await writeAttachDraft(launchAttachKey("app"), [
      { name: "other.png", type: "image/png", image: true, path: "", file: new File(["O"], "other.png", { type: "image/png" }) },
    ]);
    expect(await startFromMemo(memo())).toEqual({ ok: true, saved: true });
  });

  it("says so when the restored memo cannot be deleted after the launch", async () => {
    const shown: unknown[] = [];
    registerToastSink((m) => void shown.push(m));
    try {
      deleteMock.mockResolvedValueOnce(new Response(null, { status: 500 }));
      await startFromMemo(memo());
      useLaunchSeed.getState().onLaunched?.("s1");
      await vi.waitFor(() => expect(shown).toHaveLength(1));
      expect(String(shown[0])).toMatch(/could not be deleted|削除できませんでした/);
    } finally {
      registerToastSink(null);
    }
  });
});

// The API client stamps its selection on a request that names no tenant, so a name arriving
// between the uploads and the create would split one stash over two workspaces (#7082).
describe("a stash begun before the tenant is named", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    useTenantStore.setState({ tenant: "", resolved: false });
  });
  afterEach(() => vi.useRealTimers());
  const files = () => [new File(["A"], "a.png"), new File(["B"], "b.log")];
  const nameIt = (slug: string) => {
    tenant = slug;
    useTenantStore.setState({ tenant: slug });
  };

  it("sends nothing until the name arrives, then everything to it", async () => {
    const p = stashLaunchDraft("app", "x", files());
    await vi.advanceTimersByTimeAsync(STASH_TENANT_WAIT_MS - 1);
    expect(pasteMock).not.toHaveBeenCalled();
    expect(createMock).not.toHaveBeenCalled();
    nameIt("t1");
    expect(await p).toEqual({ ok: true });
    await vi.runAllTimersAsync();
    expect(pasteMock.mock.calls.map(([, o]) => o?.tenant)).toEqual(["t1", "t1"]);
    expect(createdIn).toEqual(["t1"]);
    expect(holdMock.mock.lastCall?.[1]).toBe("t1");
  });

  it("goes on without a tenant once init() has answered that there is none", async () => {
    const p = stashLaunchDraft("app", "x", files());
    await vi.advanceTimersByTimeAsync(0);
    expect(pasteMock).not.toHaveBeenCalled();
    useTenantStore.setState({ resolved: true });
    expect(await p).toEqual({ ok: true });
    expect(createdIn).toEqual([""]);
    await vi.runAllTimersAsync();
  });

  it("fails with nothing sent when the name does not come in time, and sends nothing later", async () => {
    // Every store subscription the wait takes has to be gone once it gave up.
    const subscribe = useTenantStore.subscribe;
    let live = 0;
    const spy = vi.spyOn(useTenantStore, "subscribe").mockImplementation((fn) => {
      const stop = subscribe(fn);
      live++;
      return () => (live--, stop());
    });
    onTestFinished(() => spy.mockRestore());
    const p = stashLaunchDraft("app", "x", files());
    await vi.advanceTimersByTimeAsync(STASH_TENANT_WAIT_MS);
    expect(await p).toEqual({ ok: false, reason: "failed" });
    expect(spy).toHaveBeenCalledTimes(1);
    expect(live).toBe(0);
    nameIt("t1");
    await vi.runAllTimersAsync();
    expect(pasteMock).not.toHaveBeenCalled();
    expect(createMock).not.toHaveBeenCalled();
    expect(holdMock).not.toHaveBeenCalled();
  });
});

// Another tab or device can sweep the memo images from a list read before the memo existed
// (#6516). The uploads are held until the create was answered, so their grace period only
// starts once the memo is there to name them.
describe("held uploads", () => {
  beforeEach(() => vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] }));
  afterEach(() => vi.useRealTimers());
  const ok = (f: File) => ({ status: 201, path: "/m/paste-1-" + f.name, name: "paste-1-" + f.name });
  const released = (names: string[], t = "", keepalive = true) => [names, t, true, { keepalive, signal: expect.any(AbortSignal) }];

  it("holds a stash's uploads until the create was answered, then releases them once", async () => {
    tenant = "t1";
    let answer!: (v: unknown) => void;
    createMock.mockImplementationOnce(() => new Promise((r) => (answer = r)));
    const p = stashLaunchDraft("app", "x", [new File(["A"], "a.png"), new File(["B"], "b.log")]);
    await vi.waitFor(() => expect(createMock).toHaveBeenCalled());
    expect(pasteMock.mock.calls.map(([, o]) => o)).toEqual([
      { hold: true, tenant: "t1", user: "" },
      { hold: true, tenant: "t1", user: "" },
    ]);
    expect(holdMock).not.toHaveBeenCalled();
    answer({ id: "stashed" });
    expect(await p).toEqual({ ok: true });
    await vi.runAllTimersAsync();
    expect(holdMock.mock.calls).toEqual([released(["paste-1-a.png", "paste-1-b.log"], "t1")]);
  });

  // The memo goes where its files are: one created in the tenant the picker moved to could open
  // none of them.
  it("keeps the uploads, the memo and the release in the tenant the stash started in", async () => {
    tenant = "t1";
    let give!: () => void;
    const gate = new Promise<void>((r) => (give = r));
    pasteMock.mockImplementationOnce(async (f: File) => {
      await gate;
      return ok(f);
    });
    const p = stashLaunchDraft("app", "x", [new File(["A"], "a.png"), new File(["B"], "b.png")]);
    await vi.waitFor(() => expect(pasteMock).toHaveBeenCalledTimes(1));
    tenant = "t2"; // the picker moves while the first upload is on the wire
    give();
    expect(await p).toEqual({ ok: true });
    await vi.runAllTimersAsync();
    expect(pasteMock.mock.calls.map(([, o]) => o?.tenant)).toEqual(["t1", "t1"]);
    expect(createdIn).toEqual(["t1"]);
    expect(holdMock.mock.calls).toEqual([released(["paste-1-a.png", "paste-1-b.png"], "t1")]);
  });

  it("names the member the stash was made as on all of it, whoever signs in meanwhile", async () => {
    user = "first";
    pasteMock.mockImplementationOnce(async (f: File) => {
      user = "second"; // this tab learns of the sign-in while the first upload is on the wire
      return ok(f);
    });
    expect(await stashLaunchDraft("app", "x", [new File(["A"], "a.png"), new File(["B"], "b.png")])).toEqual({ ok: true });
    expect(pasteMock.mock.calls.map(([, o]) => o?.user)).toEqual(["first", "first"]);
    expect(createdAs).toEqual(["first"]);
  });

  it("sends everything to the tenant the caller names, not the one selected now", async () => {
    tenant = "t2";
    expect(await stashLaunchDraft("app", "p", [new File(["x"], "a.png", { type: "image/png" })], "t1")).toEqual({ ok: true });
    expect(pasteMock.mock.lastCall?.[1]).toEqual({ hold: true, tenant: "t1", user: "" });
    expect(createdIn).toEqual(["t1"]);
    expect(holdMock.mock.lastCall?.slice(0, 3)).toEqual([["paste-1-a.png"], "t1", true]);
  });

  it("releases what was uploaded when the stash fails", async () => {
    const failures: Array<[string, () => void]> = [
      ["the create answers an error", () => createMock.mockResolvedValueOnce({ error: { code: "x" } })],
      ["the create rejects", () => createMock.mockRejectedValueOnce(new Error("offline"))],
      ["the second upload is too large", () => pasteMock.mockImplementation(async (f: File) => (f.name === "b.png" ? { status: 413 } : ok(f)))],
      [
        "the second upload rejects",
        () =>
          pasteMock.mockImplementation(async (f: File) => {
            if (f.name === "b.png") throw new Error("offline");
            return ok(f);
          }),
      ],
    ];
    for (const [what, arrange] of failures) {
      holdMock.mockClear();
      pasteMock.mockReset();
      pasteMock.mockImplementation(async (f: File) => ok(f));
      arrange();
      const r = await stashLaunchDraft("app", "x", [new File(["A"], "a.png"), new File(["B"], "b.png")]);
      expect(r.ok, what).toBe(false);
      await vi.runAllTimersAsync();
      const want = what.includes("upload") ? ["paste-1-a.png"] : ["paste-1-a.png", "paste-1-b.png"];
      expect(holdMock.mock.calls, what).toEqual([released(want)]);
    }
    pasteMock.mockReset();
    pasteMock.mockImplementation(async (f: File) => ok(f));
  });

  it("asks for no release when nothing was uploaded", async () => {
    expect(await stashLaunchDraft("app", "x", [])).toEqual({ ok: true });
    await vi.runAllTimersAsync();
    expect(holdMock).not.toHaveBeenCalled();
  });

  // A release that does not arrive would keep the files for the hold's lifetime, days instead of
  // the grace period.
  it("asks again for a release that was refused or lost, and stops once one arrives", async () => {
    holdMock
      .mockResolvedValueOnce(new Response(null, { status: 502 }))
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce(new Response(null, { status: 204 }));
    expect(await stashLaunchDraft("app", "x", [new File(["A"], "a.png")])).toEqual({ ok: true });
    await vi.advanceTimersByTimeAsync(0);
    expect(holdMock).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(STASH_RELEASE_RETRY_MS[0]);
    expect(holdMock).toHaveBeenCalledTimes(2);
    await vi.runAllTimersAsync();
    // Only the first try is keepalive: a retry may follow a refusal of the keepalive budget.
    expect(holdMock.mock.calls).toEqual([
      released(["paste-1-a.png"]),
      released(["paste-1-a.png"], "", false),
      released(["paste-1-a.png"], "", false),
    ]);
  });

  it("gives up on a release left unanswered and asks again", async () => {
    holdMock.mockImplementationOnce(
      (_n, _t, _r, opts) => new Promise((_, fail) => opts?.signal?.addEventListener("abort", () => fail(new Error("aborted")))),
    );
    expect(await stashLaunchDraft("app", "x", [new File(["A"], "a.png")])).toEqual({ ok: true });
    await vi.advanceTimersByTimeAsync(STASH_RELEASE_TIMEOUT_MS - 1);
    expect(holdMock).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1 + STASH_RELEASE_RETRY_MS[0]);
    expect(holdMock).toHaveBeenCalledTimes(2);
    await vi.runAllTimersAsync();
    expect(holdMock).toHaveBeenCalledTimes(2); // the second one arrived
    // The answered try's timer was cleared: nothing aborts a request that already succeeded.
    expect(holdMock.mock.calls[1][3]?.signal?.aborted).toBe(false);
  });

  // The browser refuses a keepalive body past its 64 KiB budget before sending it. The names are
  // as long as the agent makes them (paste-<19 digits>-<name>, 74 bytes).
  const stashOf = (n: number) => Array.from({ length: n }, (_, i) => new File(["A"], `${String(i).padStart(66, "0")}`));

  it("sends a release that fits the keepalive budget keepalive", async () => {
    const files = stashOf(500);
    expect(new TextEncoder().encode(JSON.stringify({ names: files.map((f) => "paste-1-" + f.name), release: true })).length).toBeGreaterThan(32 * 1024);
    expect(await stashLaunchDraft("app", "x", files)).toEqual({ ok: true });
    await vi.runAllTimersAsync();
    expect(holdMock).toHaveBeenCalledTimes(1);
    expect(holdMock.mock.calls[0][0]).toHaveLength(500);
    expect(holdMock.mock.calls[0][3]?.keepalive).toBe(true);
  });

  // Too large for keepalive, the release would not survive a tab closed on the stash's answer,
  // so the answer waits for its first try, at most until that try times out.
  it("answers a stash too large for keepalive only once its first release try is over", async () => {
    let started!: () => void;
    const asked = new Promise<void>((r) => (started = r));
    holdMock.mockImplementationOnce((_n, _t, _r, opts) => {
      started();
      return new Promise((_, fail) => opts?.signal?.addEventListener("abort", () => fail(new Error("aborted"))));
    });
    let answered = false;
    const p = stashLaunchDraft("app", "x", stashOf(1000)).then((r) => ((answered = true), r));
    await asked; // not vi.waitFor: it moves the fake clock while it polls
    expect(holdMock.mock.calls[0][3]?.keepalive).toBe(false);
    await vi.advanceTimersByTimeAsync(STASH_RELEASE_TIMEOUT_MS - 1);
    expect(answered).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(await p).toEqual({ ok: true });
    await vi.runAllTimersAsync();
    expect(holdMock).toHaveBeenCalledTimes(2); // asked again behind the answer
    expect(holdMock.mock.calls[1][3]?.keepalive).toBe(false);
  });

  it("answers a small stash without waiting for its release", async () => {
    holdMock.mockImplementationOnce(() => new Promise(() => {}));
    expect(await stashLaunchDraft("app", "x", [new File(["A"], "a.png")])).toEqual({ ok: true });
  });

  it("gives up after its last retry, without an unhandled rejection", async () => {
    const stray: unknown[] = [];
    const onStray = (e: unknown) => void stray.push(e);
    // jsdom reports an unhandled rejection to the window, node to the process.
    process.on("unhandledRejection", onStray);
    window.addEventListener("unhandledrejection", onStray);
    try {
      holdFails = true;
      expect(await stashLaunchDraft("app", "x", [new File(["A"], "a.png")])).toEqual({ ok: true });
      await vi.runAllTimersAsync();
      expect(holdMock).toHaveBeenCalledTimes(1 + STASH_RELEASE_RETRY_MS.length);
      vi.useRealTimers();
      await new Promise((r) => setTimeout(r, 20));
      expect(stray).toEqual([]);
    } finally {
      process.off("unhandledRejection", onStray);
      window.removeEventListener("unhandledrejection", onStray);
    }
  });
});

describe("canStartFromMemo", () => {
  it("offers only the member's own text memos with something in them", () => {
    expect(canStartFromMemo(memo())).toBe(true);
    expect(canStartFromMemo(memo({ body: "", attachments: [] }))).toBe(false);
    expect(canStartFromMemo(memo({ body: "", attachments: [{ path: "/x/a", name: "paste-1.png" }] }))).toBe(true);
    expect(canStartFromMemo(memo({ kind: "file" }))).toBe(false);
    expect(canStartFromMemo(memo({ origin: { itemId: "i", sender: "a" } }))).toBe(false);
  });
});

describe("attachment names", () => {
  it("tells images from other files and shows a file's original name", () => {
    expect(isMemoImageName("paste-12.png")).toBe(true);
    expect(isMemoImageName("paste-12-run.log")).toBe(false);
    expect(memoAttachmentLabel("paste-12-run.log")).toBe("run.log");
    expect(memoAttachmentLabel("paste-12.jpg")).toBe("paste-12.jpg");
  });
});

// The stash's reads and writes all go to the tenant selected when it began, and a dialog is not
// opened over a selection that has left it (#6929).
describe("a tenant switch around a draft set-aside", () => {
  const image = () => new File(["I"], "paste-1.png", { type: "image/png" });
  const draft = async (text: string) => {
    localStorage.setItem("af.launch-prompt.app", text);
    await writeAttachDraft(launchAttachKey("app"), [{ name: "paste-1.png", type: "image/png", image: true, path: "", file: image() }]);
  };
  beforeEach(() => {
    tenant = "first";
    useTenantStore.setState({ tenant: "first", resolved: true });
  });

  it.each([
    ["the draft read", () => onGet(1, () => (tenant = "second"))],
    [
      "the memo-list read",
      () => {
        onList = () => (tenant = "second");
        return () => {};
      },
    ],
    [
      "the stored-file read",
      () => {
        onFetch = () => (tenant = "second");
        return () => {};
      },
    ],
  ])("saves to the tenant selected at the start when it switches during %s", async (_name, arm) => {
    await draft("本文");
    served = { "paste-1.png": "OTHER" }; // same shape, other bytes: compared, then saved
    const undo = arm();
    try {
      expect(await startFromMemo(memo())).toEqual({ ok: false, reason: "moved", screen: "first", saved: true });
    } finally {
      undo();
    }
    expect(listedIn).toEqual(["first"]);
    expect(fetchedIn).toEqual(["first"]);
    expect(pasteMock.mock.calls.map(([, o]) => o?.tenant)).toEqual(["first"]);
    expect(createdIn).toEqual(["first"]);
    expect(holdMock.mock.calls.map((c) => c[1])).toEqual(["first"]);
    expect(readLaunchPrompt("app")).toBe("本文");
    expect(await readAttachDraft(launchAttachKey("app"))).toHaveLength(1);
    expect(useLaunchTarget.getState().target).toBeNull();
    expect(useLaunchSeed.getState().prompt).toBe("");
  });

  it("saves as the member signed in at the start when that changes during the memo-list read", async () => {
    user = "a@example.com";
    onList = () => (user = "b@example.com");
    await draft("本文");
    served = { "paste-1.png": "OTHER" };
    await startFromMemo(memo());
    expect(pasteMock.mock.calls.map(([, o]) => o?.user)).toEqual(["a@example.com"]);
    expect(createdAs).toEqual(["a@example.com"]);
  });

  // The draft box is shared by the same-named repository of every tenant, and the new screen is
  // told nothing: a cleared box there would be a draft gone without a word.
  it("keeps the draft in the dialog after a switch of both sides during the save", async () => {
    await draft("書きかけ");
    createMock.mockImplementationOnce(async () => {
      tenant = "second";
      useTenantStore.setState({ tenant: "second" });
      return { id: "stashed" };
    });
    const r = await startFromMemo(memo());
    expect(r).toEqual({ ok: false, reason: "moved", screen: "first", saved: true });
    const said: string[] = [];
    toastDraftStash(r, (m) => said.push(m));
    expect(said).toEqual([]);
    expect(readLaunchPrompt("app")).toBe("書きかけ");
    expect(await readAttachDraft(launchAttachKey("app"))).toHaveLength(1);
  });

  // The one case that empties the box before the switch is seen: the new screen is told where the
  // draft is, since nothing else there would.
  it.each([
    ["a saved draft", "書きかけ", true],
    ["an untouched copy of the memo", "本文", false],
  ])("says where %s went when it switches while the draft is being cleared", async (_name, text, saved) => {
    await draft(text);
    served = { "paste-1.png": "I" };
    const orig = IDBObjectStore.prototype.delete;
    IDBObjectStore.prototype.delete = function (this: IDBObjectStore, q: IDBValidKey | IDBKeyRange) {
      tenant = "second";
      useTenantStore.setState({ tenant: "second" });
      return orig.call(this, q);
    };
    const said: string[] = [];
    try {
      const r = await startFromMemo(memo());
      expect(r).toEqual({ ok: false, reason: "moved", screen: "first", ...(saved ? { saved } : {}), cleared: true });
      toastDraftStash(r, (m) => said.push(m));
    } finally {
      IDBObjectStore.prototype.delete = orig;
    }
    expect(said).toEqual([tr("memo.start_draft_left", { tenant: "first" })]);
    expect(said[0]).toContain("first");
    expect(createdIn).toEqual(saved ? ["first"] : []);
    expect(useLaunchTarget.getState().target).toBeNull();
  });

  // A first visit whose tenants are still loading (the CP booting): nothing to pin to yet, and
  // the name arriving is not a switch.
  it("waits for the tenant to be named before sending anything", async () => {
    tenant = "";
    useTenantStore.setState({ tenant: "", resolved: false });
    await draft("書きかけ");
    const p = startFromMemo(memo());
    await new Promise((r) => setTimeout(r, 20));
    expect([...listedIn, ...createdIn]).toEqual([]);
    expect(pasteMock).not.toHaveBeenCalled();
    tenant = "first";
    useTenantStore.setState({ tenant: "first" });
    expect(await p).toEqual({ ok: true, saved: true });
    expect(listedIn).toEqual(["first"]);
    expect(createdIn).toEqual(["first"]);
  });

  describe("when the name does not come", () => {
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
      tenant = "";
      useTenantStore.setState({ tenant: "", resolved: false });
    });
    afterEach(() => vi.useRealTimers());

    it("gives the draft set-aside up in time, keeping the draft and opening nothing", async () => {
      await draft("書きかけ");
      let answer: unknown;
      void startFromMemo(memo()).then((r) => (answer = r));
      await vi.advanceTimersByTimeAsync(STASH_TENANT_WAIT_MS - 1);
      expect(answer).toBeUndefined();
      await vi.advanceTimersByTimeAsync(1);
      await vi.waitFor(() => expect(answer).toEqual({ ok: false, reason: "failed" }));
      const said: string[] = [];
      toastDraftStash(answer as Parameters<typeof toastDraftStash>[0], (m) => said.push(m));
      expect(said).toEqual([tr("memo.start_draft_failed")]);
      // A name arriving afterwards revives nothing.
      tenant = "first";
      useTenantStore.setState({ tenant: "first" });
      await vi.runAllTimersAsync();
      expect([...listedIn, ...createdIn]).toEqual([]);
      expect(pasteMock).not.toHaveBeenCalled();
      expect(readLaunchPrompt("app")).toBe("書きかけ");
      expect(await readAttachDraft(launchAttachKey("app"))).toHaveLength(1);
      expect(useLaunchTarget.getState().target).toBeNull();
      expect(useLaunchSeed.getState().prompt).toBe("");
    });

    // Either half alone is a draft that was not saved.
    it.each([
      ["only text", () => Promise.resolve(localStorage.setItem("af.launch-prompt.app", "書きかけ"))],
      ["only a file", () => writeAttachDraft(launchAttachKey("app"), [{ name: "paste-1.png", type: "image/png", image: true, path: "", file: image() }])],
    ])("gives up over a draft of %s too", async (_name, arrange) => {
      await arrange();
      let answer: unknown;
      void startFromMemo(memo()).then((r) => (answer = r));
      await vi.advanceTimersByTimeAsync(STASH_TENANT_WAIT_MS);
      await vi.waitFor(() => expect(answer).toEqual({ ok: false, reason: "failed" }));
      expect(useLaunchTarget.getState().target).toBeNull();
    });

    // A draft rewritten under every read cannot be called empty.
    it("opens nothing when the draft keeps changing under the read", async () => {
      const orig = IDBObjectStore.prototype.get;
      IDBObjectStore.prototype.get = function (this: IDBObjectStore, q: IDBValidKey | IDBKeyRange) {
        const req = orig.call(this, q);
        void writeAttachDraft(launchAttachKey("app"), [{ name: "paste-1.png", type: "image/png", image: true, path: "", file: image() }]);
        return req;
      };
      let answer: unknown;
      try {
        void startFromMemo(memo()).then((r) => (answer = r));
        await vi.advanceTimersByTimeAsync(STASH_TENANT_WAIT_MS);
        await vi.waitFor(() => expect(answer).toEqual({ ok: false, reason: "changed" }));
      } finally {
        IDBObjectStore.prototype.get = orig;
      }
      expect(useLaunchTarget.getState().target).toBeNull();
    });

    // Nothing to save is not a failed save: the memo still opens its dialog.
    it("opens the memo over an empty draft once the wait is given up", async () => {
      let answer: unknown;
      void startFromMemo(memo()).then((r) => (answer = r));
      await vi.advanceTimersByTimeAsync(STASH_TENANT_WAIT_MS);
      await vi.waitFor(() => expect(answer).toEqual({ ok: true }));
      expect([...listedIn, ...createdIn]).toEqual([]);
      expect(useLaunchTarget.getState().target?.name).toBe("app");
      expect(useLaunchSeed.getState().prompt).toBe("本文");
    });
  });

  it("opens nothing over an empty draft when it switches during the read", async () => {
    const undo = onGet(1, () => (tenant = "second"));
    try {
      expect(await startFromMemo(memo())).toEqual({ ok: false, reason: "moved", screen: "first" });
    } finally {
      undo();
    }
    expect(useLaunchTarget.getState().target).toBeNull();
  });

  it("sends nothing when the request side and the screen are already apart", async () => {
    await draft("書きかけ");
    tenant = "second";
    expect(await startFromMemo(memo())).toEqual({ ok: false, reason: "moved", screen: "first" });
    expect([...listedIn, ...createdIn]).toEqual([]);
    expect(pasteMock).not.toHaveBeenCalled();
    expect(readLaunchPrompt("app")).toBe("書きかけ");
    expect(await readAttachDraft(launchAttachKey("app"))).toHaveLength(1);
    expect(useLaunchTarget.getState().target).toBeNull();
  });

  it("says where the draft went only while the screen still shows the stash's tenant", () => {
    const said: string[] = [];
    const result = { ok: false, reason: "moved", screen: "first", saved: true } as const;
    toastDraftStash(result, (m) => said.push(m));
    expect(said).toEqual([tr("memo.start_draft_saved"), tr("handoff.scope_mismatch")]);
    said.length = 0;
    useTenantStore.setState({ tenant: "second" });
    toastDraftStash(result, (m) => said.push(m));
    expect(said).toEqual([]);
  });
});
