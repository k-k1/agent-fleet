// A logout in any tab, and the tab that was doing something else meanwhile. One jsdom page stands
// for a tab at a time; resetMemberStore + startMemberStore is its reload.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { readAttachDraft, resetAttachDraftDB, clearAttachDraft, writeAttachDraft } from "./attachDraft.ts";
import { SIGNED_OUT_PREFIX } from "./keptStorageKeys.ts";
import { endMemberStore, isSignedOutElsewhere, resetMemberStore, startMemberStore } from "./memberStore.ts";

const DRAFT = "af.memo-draft";
const staged = [{ name: "shot.png", type: "image/png", image: false, path: "/p/shot.png" }];

const reload = () => {
  resetMemberStore();
  startMemberStore();
};
/** A page that started when `mark` was the last logout it could see: also a tab from before a
 *  logout, whose view of the store is still that old one. The real mark is put back after. */
const markKeys = () => Object.keys(localStorage).filter((k) => k.startsWith(SIGNED_OUT_PREFIX));
const lastMark = () => markKeys().map((k) => k.slice(SIGNED_OUT_PREFIX.length)).sort().at(-1) ?? null;
const pageOf = (mark: string) => {
  const now = markKeys();
  for (const k of now) localStorage.removeItem(k);
  if (mark) localStorage.setItem(SIGNED_OUT_PREFIX + mark, "1");
  reload();
  for (const k of now) localStorage.setItem(k, "1");
};
const OUT = "2000.out";
/** The names as stored, generations included. */
const stored = () => Object.keys(localStorage).join("\n");
/** What another tab's logout looks like from here: its mark, then the event. */
const logoutElsewhere = (mark: string) => {
  localStorage.setItem(SIGNED_OUT_PREFIX + mark, "1");
  window.dispatchEvent(new StorageEvent("storage", { key: SIGNED_OUT_PREFIX + mark, newValue: "1" }));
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
    expect(await readAttachDraft("af.launch-attach.repo")).toEqual([]);

    localStorage.setItem(DRAFT, "written back");
    sessionStorage.setItem("af.mirror-unconfirmed", "written back");
    await writeAttachDraft("af.launch-attach.repo", staged);
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    expect(await readAttachDraft("af.launch-attach.repo")).toEqual([]);
    // The device's look is there for the next page, the member's history is not.
    reload();
    expect(JSON.parse(localStorage.getItem("af-display-settings")!)).toEqual({ theme: "light" });
  });

  it("leaves a mark that names nobody", async () => {
    await endMemberStore();
    expect(lastMark()).toMatch(/^\d+\.[0-9a-z]+$/);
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

// A tab may open and write under the new generation while the clearing one still waits for its
// database.
describe("the logout's own clearing", () => {
  it("leaves what is of a later generation", async () => {
    const later = "9999999999999999.z";
    const key = "af.launch-attach.repo";
    pageOf(later);
    await writeAttachDraft(key, staged);
    localStorage.setItem(DRAFT, "later");
    pageOf("");
    for (const k of markKeys()) localStorage.removeItem(k);
    await endMemberStore(); // its mark is the clock's: older than `later`
    pageOf(later);
    expect(localStorage.getItem(DRAFT)).toBe("later");
    expect(await readAttachDraft(key)).toHaveLength(staged.length);
  });
});

describe("two logouts at once", () => {
  it.each([
    ["in order", "2000.a", "2000.b"],
    ["the other way round", "2000.b", "2000.a"],
  ])("end in the same generation, heard %s", (_n, first, second) => {
    logoutElsewhere(first);
    logoutElsewhere(second);
    reload();
    localStorage.setItem(DRAFT, "mine");
    expect(Object.keys(localStorage)).toContain(`${DRAFT}\u00012000.b`);
  });

  it("do not move a page's own generation back", () => {
    pageOf("2000.b");
    logoutElsewhere("2000.a");
    localStorage.setItem(DRAFT, "mine");
    expect(localStorage.getItem(DRAFT)).toBe("mine");
    expect(isSignedOutElsewhere()).toBe(false);
  });
});

describe("a logout in another tab", () => {
  it("removes what this tab wrote before hearing, and stops the tab", () => {
    localStorage.setItem(DRAFT, "written back");
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    logoutElsewhere(OUT);
    expect(stored()).not.toContain(DRAFT);
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    localStorage.setItem(DRAFT, "typed on");
    expect(stored()).not.toContain(DRAFT);
    expect(isSignedOutElsewhere()).toBe(true);
  });

  it("stores again once it is reloaded, which keeps what the next sign-in writes", () => {
    logoutElsewhere(OUT);
    reload();
    localStorage.setItem(DRAFT, "after signing in");
    reload();
    expect(localStorage.getItem(DRAFT)).toBe("after signing in");
  });

  it("is heard by channel where no mark could be stored", async () => {
    const other = new BroadcastChannel("af.signed-out");
    other.postMessage(OUT);
    await vi.waitFor(() => expect(isSignedOutElsewhere()).toBe(true));
    other.close();
  });

  it("is seen by a page back from the back/forward cache", () => {
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    localStorage.setItem(SIGNED_OUT_PREFIX + OUT, "1"); // no event
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    expect(isSignedOutElsewhere()).toBe(true);
  });

  it("leaves a page back from the cache alone when there was none", () => {
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    localStorage.setItem(DRAFT, "x");
    expect(localStorage.getItem(DRAFT)).toBe("x");
  });

  it("keeps the screen behind the cover from its shortcuts", () => {
    const shortcut = vi.fn();
    window.addEventListener("keydown", shortcut, true);
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "k", bubbles: true }));
    logoutElsewhere(OUT);
    document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "k", bubbles: true }));
    window.removeEventListener("keydown", shortcut, true);
    expect(shortcut).toHaveBeenCalledTimes(1);
  });
});

// A tab from before the logout that has not heard of it can run at any time after.
describe("a tab of the ended sign-in, beside the next one's", () => {
  it("cannot be read back, however late it writes, also when it then closes", () => {
    pageOf(OUT);
    localStorage.setItem(DRAFT, "the next sign-in's");
    pageOf("");
    localStorage.setItem(DRAFT, "the old one's");
    pageOf(OUT);
    expect(localStorage.getItem(DRAFT)).toBe("the next sign-in's");
    expect(stored()).not.toContain("the old one's");
    expect(Object.values({ ...localStorage })).not.toContain("the old one's");
  });

  it("removes neither by a late send nor by hearing late, also the same text", () => {
    pageOf("");
    localStorage.setItem(DRAFT, "same");
    pageOf(OUT);
    localStorage.setItem(DRAFT, "same");
    pageOf("");
    localStorage.removeItem(DRAFT);
    logoutElsewhere(OUT);
    pageOf(OUT);
    expect(localStorage.getItem(DRAFT)).toBe("same");
  });

  it("is told of the others' changes only under their own generation", () => {
    pageOf(OUT);
    const keys: (string | null)[] = [];
    const on = (e: StorageEvent) => keys.push(e.key);
    window.addEventListener("storage", on);
    for (const key of [`${DRAFT}\u0001${OUT}`, DRAFT]) window.dispatchEvent(new StorageEvent("storage", { key }));
    window.removeEventListener("storage", on);
    expect(keys).toEqual([DRAFT, ""]);
  });

  it("keeps its attachments out of theirs: writing, clearing and opening the database", async () => {
    const key = "af.launch-attach.repo";
    const theirs = [{ name: "new.txt", type: "text/plain", image: false, path: "/p/new.txt" }];
    pageOf(OUT);
    await writeAttachDraft(key, theirs);
    pageOf("");
    resetAttachDraftDB(); // a late first open, which prunes
    await writeAttachDraft(key, staged);
    await clearAttachDraft(key);
    pageOf(OUT);
    expect((await readAttachDraft(key)).map((a) => a.name)).toEqual(["new.txt"]);
  });

  it("is not handed its own attachments by a page after the logout", async () => {
    const key = "af.launch-attach.repo";
    await writeAttachDraft(key, staged);
    pageOf(OUT);
    expect(await readAttachDraft(key)).toEqual([]);
  });
});

describe("the next start", () => {
  it("removes what a tab closed before it heard had left, and keeps how the device looks", async () => {
    localStorage.setItem(DRAFT, "left behind");
    localStorage.setItem("af-display-settings", JSON.stringify({ theme: "light", launchHistory: 1 }));
    sessionStorage.setItem("af.mirror-unconfirmed", "left behind");
    pageOf(OUT);
    expect(stored()).not.toContain(DRAFT);
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    expect(JSON.parse(localStorage.getItem("af-display-settings")!)).toEqual({ theme: "light" });
  });

  it("touches nothing where nobody logged out", () => {
    localStorage.setItem(DRAFT, "mine");
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    reload();
    expect(localStorage.getItem(DRAFT)).toBe("mine");
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBe("mine");
  });

  it("starts a later generation also when the clock has gone back", async () => {
    localStorage.setItem(`${SIGNED_OUT_PREFIX}99999999999999.x`, "1");
    await endMemberStore();
    expect(parseInt(lastMark()!, 10)).toBe(100000000000000);
    expect(markKeys()).toHaveLength(1);
  });
});

describe("the shares handed to the service worker", () => {
  it("of an ended generation are removed, and the worker is told the new one", async () => {
    const entries = new Map<string, Response>();
    const cache = {
      put: async (k: string, v: Response) => void entries.set(k, v),
      match: async (k: string | { url: string }) => entries.get(typeof k === "string" ? k : k.url),
      delete: async (k: string | { url: string }) => entries.delete(typeof k === "string" ? k : k.url),
      keys: async () => [...entries.keys()].map((url) => ({ url })),
    };
    vi.stubGlobal("caches", { open: async () => cache });
    const share = (id: string, of: string) =>
      entries.set(`${location.origin}/__afshare__/${id}/data`, new Response("{}", { headers: { "x-af-generation": of } }));
    entries.set(`${location.origin}/__afshare__/generation/1000.late`, new Response(""));
    share("old", "");
    share("new", OUT);
    pageOf(OUT);
    await vi.waitFor(() => expect([...entries.keys()].map((k) => k.split("__afshare__/")[1]).sort()).toEqual([`generation/${OUT}`, "new/data"]));
    // A page of an older generation writing late does not set the worker back.
    pageOf("1500.late");
    await new Promise((done) => setTimeout(done, 20));
    expect([...entries.keys()].some((k) => k.endsWith(`generation/${OUT}`))).toBe(true);
  });
});

describe("a full store", () => {
  it("is marked once clearing has made room", async () => {
    const real = Storage.prototype.setItem;
    let refused = 0;
    resetMemberStore();
    const full = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k, v) {
      if (k.startsWith(SIGNED_OUT_PREFIX) && this.getItem(DRAFT) !== null) {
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
    expect(lastMark()).not.toBeNull();
  });
});
