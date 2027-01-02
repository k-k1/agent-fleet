// A sign-in that expires and another member's in its place: no logout between them.
import "fake-indexeddb/auto";
import { beforeEach, describe, expect, it } from "vitest";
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
    ["named by the settings copy", "t|a@example.invalid", ["mine", "prompt", 1]],
    ["of somebody else", "t|b@example.invalid", [null, null, 0]],
    ["mixed", "mixed", [null, null, 0]],
    ["absent", null, [null, null, 0]],
  ])("treats text from before owners, %s", async (_n, settings, left) => {
    reload();
    await written();
    if (settings) localStorage.setItem("af-display-settings-owner", settings);
    await signIn(A);
    expect(await held()).toEqual(left);
  });

  it("does not reload a browser with nothing kept", async () => {
    expect(await signIn(A)).toBe(true);
  });

  it("covers a page that finds another member in place", async () => {
    await signIn(A);
    expect(await claimStore(B)).toBe(false);
    expect(isSignedOutElsewhere()).toBe(true);
  });
});
