// The record of who is signed in here, as the service worker reads it (public/sw.js).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const store = new Map<string, string>();
let failPut = false;
let onPut: () => Promise<void> = () => Promise.resolve();
const KEY = new URL("__afpush__/owner", document.baseURI).toString();

let owner: typeof import("./pushOwner.ts");
beforeEach(async () => {
  store.clear();
  failPut = false;
  onPut = () => Promise.resolve();
  vi.stubGlobal("caches", {
    open: async (name: string) => ({
      put: async (key: string, res: Response) => {
        await onPut();
        if (failPut) throw new Error("quota");
        store.set(`${name} ${key}`, await res.text());
      },
    }),
    delete: async (name: string) => {
      for (const k of [...store.keys()]) if (k.startsWith(`${name} `)) store.delete(k);
      return true;
    },
  });
  vi.resetModules();
  owner = await import("./pushOwner.ts");
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});
const record = () => store.get(`af-push-owner-v1 ${KEY}`);

describe("the push owner record", () => {
  it("holds the account the CP named, and nobody after a sign-out", async () => {
    await owner.recordPushOwner("id-a");
    expect(record()).toBe("id-a");
    await owner.recordPushSignedOut(1000);
    expect(record()).toBe("");
  });
  it("ignores an answer that arrives while the page is signing out, and takes one after that", async () => {
    vi.useFakeTimers();
    await owner.recordPushSignedOut(1000);
    await owner.recordPushOwner("id-a");
    expect(record()).toBe("");
    vi.advanceTimersByTime(1000);
    await owner.recordPushOwner("id-a");
    expect(record()).toBe("id-a");
  });
  it("puts the account back when a sign-out was called off, and writes nothing when none is known", async () => {
    vi.useFakeTimers();
    await owner.restorePushOwner();
    expect(record()).toBeUndefined();
    await owner.recordPushOwner("id-a");
    await owner.recordPushSignedOut(1000);
    vi.advanceTimersByTime(1000);
    await owner.restorePushOwner();
    expect(record()).toBe("id-a");
  });
  it("ends as the last call left it when an earlier write is slow", async () => {
    let open!: () => void;
    onPut = () => new Promise<void>((r) => (open = r));
    const first = owner.recordPushOwner("id-a");
    await vi.waitFor(() => expect(open).toBeTypeOf("function"));
    onPut = () => Promise.resolve();
    const second = owner.recordPushSignedOut(1000);
    open();
    await Promise.all([first, second]);
    expect(record()).toBe("");
  });
  it("drops an old record it could not replace, rather than hide the new account's pushes", async () => {
    await owner.recordPushOwner("id-a");
    failPut = true;
    await owner.recordPushOwner("id-b");
    expect(record()).toBeUndefined();
  });
  it("does nothing where there is no CacheStorage", async () => {
    vi.stubGlobal("caches", undefined);
    await expect(owner.recordPushOwner("id-a")).resolves.toBeUndefined();
  });
});
