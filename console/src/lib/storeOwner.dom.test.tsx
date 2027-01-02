// A sign-in that expires and another member's in its place: no logout between them.
import "fake-indexeddb/auto";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { readAttachDraft, writeAttachDraft } from "./attachDraft.ts";
import { resetMemberStore, startMemberStore, isSignedOutElsewhere } from "./memberStore.ts";
import { claimStore } from "./storeOwner.ts";

const DRAFT = "af.memo-draft";
const ATTACH = "af.launch-attach.repo";
const A = { resolved_user: "key-a", email: "a@example.invalid" };
const B = { resolved_user: "key-b", email: "b@example.invalid" };
const staged = [{ name: "a.txt", type: "text/plain", image: false, path: "/p/a.txt" }];

const reload = () => {
  resetMemberStore();
  startMemberStore();
};
/** The next page load of a sign-in: claims, and once more after the reload a clearing asks for. */
async function signIn(who: typeof A) {
  reload();
  if (await claimStore(who)) return true;
  reload();
  expect(await claimStore(who)).toBe(true);
  return false;
}
const written = async () => {
  localStorage.setItem(DRAFT, "mine");
  localStorage.setItem("af.launch-prompt.repo", "prompt");
  await writeAttachDraft(ATTACH, staged);
};
const held = async () => [
  localStorage.getItem(DRAFT),
  localStorage.getItem("af.launch-prompt.repo"),
  (await readAttachDraft(ATTACH)).length,
];

beforeEach(() => {
  resetMemberStore();
  localStorage.clear();
  sessionStorage.clear();
});

describe("the owner of the stored texts", () => {
  it("keeps them for the same member, and removes them for another", async () => {
    expect(await signIn(A)).toBe(true);
    await written();
    expect(await signIn(A)).toBe(true);
    expect(await held()).toEqual(["mine", "prompt", 1]);
    expect(await signIn(B)).toBe(false);
    expect(await held()).toEqual([null, null, 0]);
    // And they are not the first member's again either.
    await signIn(A);
    expect(await held()).toEqual([null, null, 0]);
  });

  it("is never given to old texts when the page dies in the middle of the change", async () => {
    await signIn(A);
    await written();
    reload();
    expect(await claimStore(B)).toBe(false); // cleared, and no reload yet
    reload();
    expect(await held()).toEqual([null, null, 0]);
  });

  it("judges nothing without an identity", async () => {
    await signIn(A);
    await written();
    expect(await claimStore({ resolved_user: "" })).toBe(true);
    expect(await claimStore({})).toBe(true);
    expect(await held()).toEqual(["mine", "prompt", 1]);
  });

  it.each([
    ["named by the settings copy, which proves nothing", "t|a@example.invalid"],
    ["of somebody else", "t|b@example.invalid"],
    ["with no settings owner", null],
  ])("removes text from before owners, %s, and only once", async (_n, settings) => {
    reload();
    await written();
    if (settings) localStorage.setItem("af-display-settings-owner", settings);
    localStorage.setItem("af-display-settings", JSON.stringify({ theme: "light", launchHistory: 1 }));
    localStorage.setItem("af.layout2.t", "panes");
    sessionStorage.setItem("af.layout2.t", "tab panes");
    expect(await signIn(A)).toBe(false);
    expect(await held()).toEqual([null, null, 0]);
    expect(localStorage.getItem("af.layout2.t")).toBe("panes");
    expect(sessionStorage.getItem("af.layout2.t")).toBe("tab panes");
    expect(JSON.parse(localStorage.getItem("af-display-settings")!)).toEqual({ theme: "light" });
    await written();
    expect(await signIn(A)).toBe(true);
    expect(await held()).toEqual(["mine", "prompt", 1]);
  });

  it("finds attachments from before owners where nothing else is kept", async () => {
    reload();
    await writeAttachDraft(ATTACH, staged);
    localStorage.clear();
    expect(await signIn(A)).toBe(false);
    expect(await readAttachDraft(ATTACH)).toEqual([]);
  });

  it("finds a share from before owners that nothing has taken", async () => {
    const url = `${location.origin}/__afshare__/1/data`;
    const entries = new Map([[url, new Response("{}")]]);
    const cache = {
      put: async (k: string, v: Response) => void entries.set(k, v),
      match: async (k: string | { url: string }) => entries.get(typeof k === "string" ? k : k.url),
      delete: async (k: string | { url: string }) => entries.delete(typeof k === "string" ? k : k.url),
      keys: async () => [...entries.keys()].map((u) => ({ url: u })),
    };
    vi.stubGlobal("caches", { open: async () => cache });
    expect(await signIn(A)).toBe(false);
    expect(entries.has(url)).toBe(false);
    vi.unstubAllGlobals();
  });

  it("does not reload a browser with nothing kept", async () => {
    expect(await signIn(A)).toBe(true);
  });

  it("lets an answer to a page from before a logout change nothing", async () => {
    await signIn(A);
    localStorage.setItem("af.signed-out.9999999999999.z", "1"); // not heard yet
    localStorage.setItem(DRAFT, "old page's");
    expect(await claimStore(B)).toBe(false);
    expect(Object.keys(localStorage).filter((k) => k.startsWith("af.signed-out."))).toHaveLength(1);
  });

  it("forgets that the store has owners when one cannot be recorded", async () => {
    await signIn(A);
    localStorage.removeItem("af.store-owner");
    const real = Storage.prototype.setItem;
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "af.store-owner") throw new Error("full");
      real.call(this, k, v);
    });
    expect(await claimStore(A)).toBe(true);
    vi.restoreAllMocks();
    expect(localStorage.getItem("af.store-owned")).toBeNull();
  });

  it("covers a page that finds another member in place", async () => {
    await signIn(A);
    expect(await claimStore(B)).toBe(false);
    expect(isSignedOutElsewhere()).toBe(true);
  });
});
