// A logout in any tab, and the tab that was doing something else meanwhile. One jsdom page stands
// for a tab at a time; resetMemberStore + startMemberStore is its reload.
import "fake-indexeddb/auto";
import { IDBFactory } from "fake-indexeddb";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { isAuthExpired } from "../core/auth/authExpired.ts";
import { readAttachDraft, resetAttachDraftDB, writeAttachDraft } from "./attachDraft.ts";
import { SIGNED_OUT_KEY, SIGNED_OUT_SWEPT_KEY } from "./keptStorageKeys.ts";
import { endMemberStore, resetMemberStore, startMemberStore } from "./memberStore.ts";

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
    expect(localStorage.getItem(SIGNED_OUT_KEY)).toMatch(/^[0-9a-z]+$/);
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
  it("clears what this tab wrote after it, and stops the tab", () => {
    // The issue's order: the logout has cleared the shared store, and this tab, which had not
    // seen that yet, writes the text back before the event reaches it.
    localStorage.setItem(DRAFT, "written back");
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    logoutElsewhere("out1");
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    localStorage.setItem(DRAFT, "typed on");
    expect(localStorage.getItem(DRAFT)).toBeNull();
    expect(isAuthExpired()).toBe(true);
  });

  it("stores again once it is reloaded, which keeps what the next sign-in writes", () => {
    logoutElsewhere("out1");
    reload();
    localStorage.setItem(DRAFT, "after signing in");
    expect(localStorage.getItem(DRAFT)).toBe("after signing in");
    reload();
    expect(localStorage.getItem(DRAFT)).toBe("after signing in");
  });

  it("heard only after somebody has started again, takes nothing of theirs", () => {
    localStorage.setItem(SIGNED_OUT_KEY, "out1");
    localStorage.setItem(SIGNED_OUT_SWEPT_KEY, "out1");
    localStorage.setItem(DRAFT, "the next sign-in's");
    sessionStorage.setItem("af.mirror-unconfirmed", "the old one's");
    window.dispatchEvent(new StorageEvent("storage", { key: SIGNED_OUT_KEY, newValue: "out1" }));
    expect(localStorage.getItem(DRAFT)).toBe("the next sign-in's");
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    localStorage.setItem(DRAFT, "the old one's");
    expect(localStorage.getItem(DRAFT)).toBe("the next sign-in's");
  });

  it("is seen by a page back from the back/forward cache", () => {
    sessionStorage.setItem("af.mirror-unconfirmed", "mine");
    localStorage.setItem(SIGNED_OUT_KEY, "out1"); // no event
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    expect(sessionStorage.getItem("af.mirror-unconfirmed")).toBeNull();
    localStorage.setItem(DRAFT, "x");
    expect(localStorage.getItem(DRAFT)).toBeNull();
  });

  it("leaves a page back from the cache alone when there was none", () => {
    window.dispatchEvent(new PageTransitionEvent("pageshow", { persisted: true }));
    localStorage.setItem(DRAFT, "x");
    expect(localStorage.getItem(DRAFT)).toBe("x");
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
