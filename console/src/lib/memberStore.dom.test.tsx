// A logout in any tab, and the tab that was doing something else meanwhile. One jsdom page stands
// for a tab at a time; resetMemberStore + startMemberStore is its reload.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { readAttachDraft, resetAttachDraftDB, sealAttachDrafts, setDraftGeneration, writeAttachDraft } from "./attachDraft.ts";
import { consumeShare } from "../features/memo/share.ts";
import { SIGNED_OUT_KEY, SIGNED_OUT_SWEPT_KEY } from "./keptStorageKeys.ts";
import { endMemberStore, isSignedOutElsewhere, resetMemberStore, startMemberStore } from "./memberStore.ts";

const DRAFT = "af.memo-draft";
const staged = [{ name: "shot.png", type: "image/png", image: false, path: "/p/shot.png" }];

const reload = () => {
  resetMemberStore();
  startMemberStore();
};
/** What another tab's logout looks like from here: its mark, then the event. */
const logoutElsewhere = (mark: string) => {
  localStorage.setItem(SIGNED_OUT_KEY, mark);
  window.dispatchEvent(new StorageEvent("storage", { key: SIGNED_OUT_KEY, newValue: mark }));
};

beforeEach(() => {
  globalThis.indexedDB = new IDBFactory();
  resetAttachDraftDB();
  resetMemberStore();
  localStorage.clear();
  sessionStorage.clear();
  startMemberStore();
});
afterEach(() => {
  resetMemberStore();
  vi.unstubAllGlobals();
});

describe("a logout in this tab", () => {
  it("removes the member's text from both Storages and the database, and stores no more", async () => {
    localStorage.setItem(DRAFT, "mine");
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    localStorage.setItem("af-left-view", "repos");
    localStorage.setItem("af-display-settings", JSON.stringify({ theme: "light", launchHistory: { items: ["mine"] } }));
    await writeAttachDraft("af.launch-attach.repo", staged);

    await endMemberStore();

    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    expect(localStorage.getItem("af-left-view")).toBe("repos");
    expect(JSON.parse(localStorage.getItem("af-display-settings")!)).toEqual({ theme: "light" });
    expect(await readAttachDraft("af.launch-attach.repo")).toEqual([]);

    localStorage.setItem(DRAFT, "written back");
    sessionStorage.setItem("af.mirror-unconfirmed", "written back");
    await writeAttachDraft("af.launch-attach.repo", staged);
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    expect(await readAttachDraft("af.launch-attach.repo")).toEqual([]);
  });

  it("leaves a mark that names nobody", async () => {
    await endMemberStore();
    expect(localStorage.getItem(SIGNED_OUT_KEY)).toMatch(/^\d+\.[0-9a-z]+$/);
  });

  it("does not hang on a database that never answers", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("caches", { delete: () => new Promise(() => {}) });
    let done = false;
    void endMemberStore().then(() => (done = true));
    await vi.advanceTimersByTimeAsync(2000);
    vi.useRealTimers();
    expect(done).toBe(true);
  });
});

describe("a logout in another tab", () => {
  it("takes back what this tab wrote after it, and stops the tab", async () => {
    // The issue's order: the logout has cleared the shared store, and this tab, which had not
    // seen that yet, writes the text back before the event reaches it.
    vi.useFakeTimers();
    localStorage.setItem(DRAFT, "written back");
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    logoutElsewhere("out1");
    await vi.advanceTimersByTimeAsync(200);
    vi.useRealTimers();
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    localStorage.setItem(DRAFT, "typed on");
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(isSignedOutElsewhere()).toBe(true);
  });

  // The event can be handled long after the logout, when somebody has signed in again. This tab's
  // view of the shared store may be older than theirs, so it clears nothing it did not write.
  it("heard late, removes neither by itself nor when asked what the next sign-in wrote", async () => {
    vi.useFakeTimers();
    localStorage.setItem(DRAFT, "the old one's");
    // The other writer is not this page, so not through its setItem: as a remote tab's write.
    resetMemberStore();
    localStorage.setItem("af.chat-draft.c1", "the next sign-in's");
    startMemberStore();
    localStorage.setItem(DRAFT, "the old one's");
    logoutElsewhere("out1");
    await vi.advanceTimersByTimeAsync(200);
    vi.useRealTimers();
    expect(localStorage.getItem("af.chat-draft.c1")).toBe("the next sign-in's");
    localStorage.removeItem("af.chat-draft.c1"); // a send of this tab's that succeeds late
    expect(localStorage.getItem("af.chat-draft.c1")).toBe("the next sign-in's");
  });

  it("keeps a key the next sign-in has since written over this tab's own", async () => {
    vi.useFakeTimers();
    localStorage.setItem(DRAFT, "the old one's");
    logoutElsewhere("out1");
    // Their write reaches the store without this page's setItem.
    Storage.prototype.setItem.call(sessionStorage, "unused", "");
    const data = new Map([[DRAFT, "the next sign-in's"]]);
    const read = vi.spyOn(Storage.prototype, "getItem").mockImplementation((k) => data.get(k) ?? null);
    await vi.advanceTimersByTimeAsync(200);
    read.mockRestore();
    vi.useRealTimers();
    expect(localStorage.getItem(DRAFT)).toBe("the old one's"); // not removed
  });

  it("stores again once it is reloaded, which keeps what the next sign-in writes", () => {
    logoutElsewhere("out1");
    reload();
    localStorage.setItem(DRAFT, "after signing in");
    expect(localStorage.getItem(DRAFT)).toBe("after signing in");
    reload();
    expect(localStorage.getItem(DRAFT)).toBe("after signing in");
  });

  it("is heard by channel where no mark could be stored", async () => {
    const other = new BroadcastChannel("af.signed-out");
    other.postMessage("out2");
    await vi.waitFor(() => expect(isSignedOutElsewhere()).toBe(true));
    other.close();
  });

  it("is seen by a page back from the back/forward cache", () => {
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    localStorage.setItem(SIGNED_OUT_KEY, "out1"); // no event
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    localStorage.setItem(DRAFT, "x");
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(isSignedOutElsewhere()).toBe(true);
  });

  it("leaves a page back from the cache alone when there was none", () => {
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    localStorage.setItem(DRAFT, "x");
    expect(localStorage.getItem(DRAFT)).toBe("x");
  });
});

describe("a full store", () => {
  it("is marked once clearing has made room", async () => {
    const real = Storage.prototype.setItem;
    let refused = 0;
    resetMemberStore();
    const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k, v) {
      if (k === SIGNED_OUT_KEY && this.getItem(DRAFT) !== null) {
        refused++;
        throw new DOMException("full", "QuotaExceededError");
      }
      real.call(this, k, v);
    });
    startMemberStore();
    localStorage.setItem(DRAFT, "mine");
    await endMemberStore();
    full.mockRestore();
    expect(refused).toBe(1);
    expect(localStorage.getItem(SIGNED_OUT_KEY)).not.toBeNull();
  });
});

describe("a draft in the database from before the logout", () => {
  const key = "af.launch-attach.repo";
  it("is never handed out, also when it was written afterwards by a tab that had not heard", async () => {
    await writeAttachDraft(key, staged); // generation ""
    localStorage.setItem(SIGNED_OUT_KEY, "out1");
    localStorage.setItem(SIGNED_OUT_SWEPT_KEY, "out1"); // a start has already been
    setDraftGeneration("out1");
    sealAttachDrafts(false);
    expect(await readAttachDraft(key)).toEqual([]);
    await writeAttachDraft(key, staged);
    expect(await readAttachDraft(key)).toHaveLength(1);
  });
});

describe("the next start", () => {
  it("clears what a tab closed before it heard had left, once", async () => {
    await writeAttachDraft("af.launch-attach.repo", staged);
    localStorage.setItem(SIGNED_OUT_KEY, "out1");
    localStorage.setItem(DRAFT, "left behind");
    sessionStorage.setItem("af.mirror-unconfirmed", "left behind");
    reload();
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    expect(await readAttachDraft("af.launch-attach.repo")).toEqual([]);
    localStorage.setItem(DRAFT, "new");
    reload();
    expect(localStorage.getItem(DRAFT)).toBe("new");
  });

  it("touches nothing where nobody logged out", () => {
    localStorage.setItem(DRAFT, "mine");
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    reload();
    expect(localStorage.getItem(DRAFT)).toBe("mine");
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBe("mine");
  });
});

describe("a share handed over before the logout", () => {
  it("is not given to the next sign-in, also when the worker stored it afterwards", async () => {
    const entries = new Map<string, Response>();
    const cache = {
      match: async (k: string) => entries.get(k),
      delete: async (k: string) => entries.delete(k),
    };
    vi.stubGlobal("caches", { open: async () => cache, delete: async () => true });
    const key = `${location.origin}/__afshare__/1/data`;
    localStorage.setItem(SIGNED_OUT_KEY, "2000.x");
    const share = async (at?: number) => {
      entries.set(key, new Response(JSON.stringify({ text: "shared", names: [], at })));
      history.replaceState(null, "", "/?share=1");
      return consumeShare();
    };
    expect(await share(1000)).toBeNull();
    expect(entries.size).toBe(0);
    expect(await share()).toBeNull();
    expect((await share(3000))?.text).toBe("shared");
  });
});
