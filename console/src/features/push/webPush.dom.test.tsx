import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const released: unknown[] = [];
const removed: string[] = [];
let releaseFails = false;
let onRemove: () => void = () => {};
let probe: () => Promise<string | null> = () => Promise.resolve("AQAB");
let addDevice: () => Promise<string> = () => Promise.resolve("dev1");
let bindingNow: { endpoint: string; token: string } | null = null;
let addBinding: { endpoint: string; token: string } | null = null;
const releasedWith: unknown[] = [];
// The signal of every release / remove request, in order.
const signals: (AbortSignal | undefined)[] = [];
vi.mock("./pushApi.ts", () => ({
  snapshotReleaseBinding: () => bindingNow,
  probePushKey: () => probe(),
  // Stores like the real one, unless the caller says the attempt is no longer wanted.
  addPushDevice: (_sub: unknown, keep: () => boolean = () => true) =>
    addDevice().then((id) => {
      if (addBinding && keep()) {
        bindingNow = addBinding;
        localStorage.setItem("af-push-release-token", addBinding.token);
      }
      return { id, binding: addBinding };
    }),
  removePushDevice: (id: string, signal?: AbortSignal) => {
    signals.push(signal);
    removed.push(id);
    onRemove();
    return Promise.resolve();
  },
  releasePushEndpoint: (sub: unknown, signal?: AbortSignal, binding?: unknown) => {
    signals.push(signal);
    releasedWith.push(binding);
    if (releaseFails) return Promise.reject(new Error("offline"));
    released.push(sub);
    return Promise.resolve();
  },
}));

// What the sign-out and the enable tell the service worker's record (pushOwner.ts), in order.
const owner: string[] = [];
let ownerWrite: () => Promise<void> = () => Promise.resolve();
vi.mock("./pushOwner.ts", () => ({
  recordPushSignedOut: (ms: number) => {
    owner.push(`out ${ms}`);
    return ownerWrite();
  },
  restorePushOwner: () => {
    owner.push("restore");
    return ownerWrite();
  },
}));

import { createHash } from "node:crypto";
// The module remembers that a sign-out started (the page never comes back from one), so each test
// loads a fresh copy.
type WebPush = typeof import("./webPush.ts");
let deviceIdFor: WebPush["deviceIdFor"];
let disablePush: WebPush["disablePush"];
let dropLocalSubscription: WebPush["dropLocalSubscription"];
let enablePush: WebPush["enablePush"];
let releasePushForSignOut: WebPush["releasePushForSignOut"];
let subscriptionMatchesKey: WebPush["subscriptionMatchesKey"];

let unsubscribed = 0;
const keyBytes = (b64: string) => Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)).buffer;
const sub = {
  options: { applicationServerKey: keyBytes("AQAB") as ArrayBuffer | null },
  toJSON: () => ({ endpoint: "https://push.example/x", keys: { p256dh: "p", auth: "a" } }),
  unsubscribe: () => {
    unsubscribed++;
    return Promise.resolve(true);
  },
};
let current: typeof sub | null = sub;
let subscribed = 0;

beforeEach(async () => {
  vi.resetModules();
  ({ deviceIdFor, disablePush, dropLocalSubscription, enablePush, releasePushForSignOut, subscriptionMatchesKey } = await import("./webPush.ts"));
  released.length = 0;
  releasedWith.length = 0;
  owner.length = 0;
  ownerWrite = () => Promise.resolve();
  signals.length = 0;
  bindingNow = null;
  addBinding = null;
  Object.defineProperty(navigator, "locks", { value: undefined, configurable: true });
  removed.length = 0;
  unsubscribed = 0;
  releaseFails = false;
  onRemove = () => {};
  probe = () => Promise.resolve("AQAB");
  addDevice = () => Promise.resolve("dev1");
  current = sub;
  localStorage.clear();
  sub.options.applicationServerKey = keyBytes("AQAB");
  subscribed = 0;
  const reg = { pushManager: { getSubscription: () => Promise.resolve(current), subscribe: () => (subscribed++, Promise.resolve(sub)) } };
  Object.defineProperty(navigator, "serviceWorker", {
    value: { getRegistration: () => Promise.resolve(reg), ready: Promise.resolve(reg) },
    configurable: true,
  });
  (window as any).PushManager = function () {};
  (window as any).Notification = { permission: "granted", requestPermission: () => Promise.resolve("granted") };
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("web push device lifecycle", () => {
  it("a subscription made with another key is replaced, the old row released first", async () => {
    sub.options.applicationServerKey = keyBytes("AgAB");
    expect(subscriptionMatchesKey(sub as unknown as PushSubscription, "AQAB")).toBe(false);
    expect(await enablePush("AQAB")).toBe("ok");
    expect(released).toEqual([sub.toJSON()]);
    expect(unsubscribed).toBe(1);
    expect(subscribed).toBe(1);
  });
  it("a failed release of the old row stops the key swap and keeps the old subscription", async () => {
    sub.options.applicationServerKey = keyBytes("AgAB");
    const api = await import("./pushApi.ts");
    vi.spyOn(api, "releasePushEndpoint").mockRejectedValueOnce(new Error("500"));
    await expect(enablePush("AQAB")).rejects.toThrow("500");
    expect(unsubscribed).toBe(0);
    expect(subscribed).toBe(0);
  });
  it("sign-out retries a subscription read that failed once, and still releases", async () => {
    let n = 0;
    const reg = {
      pushManager: { getSubscription: () => (++n === 1 ? Promise.reject(new Error("flaky")) : Promise.resolve(sub)) },
    };
    Object.defineProperty(navigator, "serviceWorker", { value: { getRegistration: () => Promise.resolve(reg) }, configurable: true });
    await releasePushForSignOut();
    expect(released).toEqual([sub.toJSON()]);
    expect(unsubscribed).toBe(1);
  });
  it("sign-out releases with the binding it took before reading the subscription", async () => {
    const taken = { endpoint: "https://push.example/x", token: "tok-at-start" };
    bindingNow = taken;
    const reg = {
      pushManager: {
        getSubscription: () => {
          bindingNow = { endpoint: "https://push.example/x", token: "another-tabs" }; // a registration lands while reading
          return Promise.resolve(sub);
        },
      },
    };
    Object.defineProperty(navigator, "serviceWorker", { value: { getRegistration: () => Promise.resolve(reg) }, configurable: true });
    await releasePushForSignOut();
    expect(releasedWith).toEqual([taken]);
  });
  it("sign-out leaves a subscription another tab created while it was reading", async () => {
    bindingNow = { endpoint: "https://push.example/not-this-one", token: "tok" };
    const reg = { pushManager: { getSubscription: () => Promise.resolve(sub) } };
    Object.defineProperty(navigator, "serviceWorker", { value: { getRegistration: () => Promise.resolve(reg) }, configurable: true });
    await releasePushForSignOut();
    expect(released).toEqual([]);
    expect(unsubscribed).toBe(0);
  });
  it("a current subscription is reused, not recreated", async () => {
    expect(await enablePush("AQAB")).toBe("ok");
    expect(subscribed).toBe(0);
    expect(released).toEqual([]);
  });
  it("a localStorage that refuses the id does not undo a registration the CP accepted", async () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new Error("quota");
    });
    expect(await enablePush("AQAB")).toBe("ok");
    expect(unsubscribed).toBe(0);
  });
  it("sign-out is bounded as a whole when the browser unsubscribe never settles", async () => {
    sub.unsubscribe = () => new Promise(() => {});
    const t0 = Date.now();
    await releasePushForSignOut(100);
    expect(Date.now() - t0).toBeLessThan(1500);
    sub.unsubscribe = () => (unsubscribed++, Promise.resolve(true));
  });
  it("sign-out ends the browser subscription even when the CP call outlasts the deadline", async () => {
    const api = await import("./pushApi.ts");
    vi.spyOn(api, "releasePushEndpoint").mockImplementation(() => new Promise(() => {}));
    await releasePushForSignOut(50);
    expect(unsubscribed).toBe(1);
  });
  it("sign-out is bounded when the release call never answers", async () => {
    const api = await import("./pushApi.ts");
    vi.spyOn(api, "releasePushEndpoint").mockImplementation(() => new Promise(() => {}));
    const t0 = Date.now();
    await releasePushForSignOut(100);
    expect(Date.now() - t0).toBeLessThan(1500);
  });
  it("sign-out releases the subscription by its keys and unsubscribes the browser", async () => {
    await releasePushForSignOut();
    expect(released).toEqual([sub.toJSON()]);
    expect(unsubscribed).toBe(1);
  });
  it("sign-out still unsubscribes locally when the CP cannot be reached", async () => {
    releaseFails = true;
    await releasePushForSignOut();
    expect(unsubscribed).toBe(1);
  });
  it("sign-out records that nobody is signed in, also without a subscription, and waits for the write", async () => {
    current = null;
    let open!: () => void;
    ownerWrite = () => new Promise<void>((r) => (open = r));
    let left = false;
    const out = releasePushForSignOut(1000).then(() => (left = true));
    await new Promise((r) => setTimeout(r, 20));
    // Held for as long as new enables are refused.
    expect(owner).toEqual(["out 6000"]);
    expect(left).toBe(false);
    open();
    await out;
    expect(left).toBe(true);
  });
  it("sign-out is bounded when the record cannot be written in time", async () => {
    ownerWrite = () => new Promise(() => {});
    const t0 = Date.now();
    await releasePushForSignOut(100);
    expect(Date.now() - t0).toBeLessThan(1500);
    expect(released).toEqual([sub.toJSON()]);
  });
  it("an enable records the account again and does not wait for the write", async () => {
    ownerWrite = () => new Promise(() => {});
    expect(await enablePush("AQAB")).toBe("ok");
    expect(owner).toEqual(["restore"]);
  });
  it("sign-out does nothing for a browser with no subscription", async () => {
    current = null;
    await releasePushForSignOut();
    expect(released).toEqual([]);
  });
  it("enable remembers the device id and disable removes it from the CP before the browser", async () => {
    expect(await enablePush("AQAB")).toBe("ok");
    expect(localStorage.getItem("af-push-sub-id")).toBe("dev1");
    await disablePush();
    expect(removed).toEqual(["dev1"]);
    expect(unsubscribed).toBe(1);
    expect(localStorage.getItem("af-push-sub-id")).toBeNull();
  });
  it("denied permission subscribes nothing", async () => {
    (window as any).Notification = { permission: "denied", requestPermission: () => Promise.resolve("denied") };
    expect(await enablePush("AQAB")).toBe("denied");
    expect(localStorage.getItem("af-push-sub-id")).toBeNull();
  });

  it("subscribes with the key the CP serves now, not the one the screen loaded earlier", async () => {
    current = null;
    probe = () => Promise.resolve("AgAB"); // rotated since Settings opened
    const reg = (await navigator.serviceWorker.getRegistration())!;
    const subscribe = vi.spyOn(reg.pushManager, "subscribe");
    expect(await enablePush("AQAB")).toBe("ok");
    expect([...(subscribe.mock.calls[0]![0]!.applicationServerKey as Uint8Array)]).toEqual([2, 0, 1]);
  });
  it("replaces a subscription that matches the screen's key but not the rotated one", async () => {
    probe = () => Promise.resolve("AgAB");
    expect(await enablePush("AQAB")).toBe("ok");
    expect(released).toEqual([sub.toJSON()]);
    expect(subscribed).toBe(1);
  });
  it("falls back to the screen's key when the key read fails, and stops when the CP now has none", async () => {
    current = null;
    probe = () => Promise.reject(new Error("503"));
    expect(await enablePush("AQAB")).toBe("ok");
    expect(subscribed).toBe(1);
    subscribed = 0;
    probe = () => Promise.resolve(null);
    expect(await enablePush("AQAB")).toBe("unavailable");
    expect(subscribed).toBe(0);
  });
  it("a sign-out during subscribe() takes the new subscription back and registers nothing", async () => {
    current = null;
    let done!: () => void;
    const reg = (await navigator.serviceWorker.getRegistration())!;
    vi.spyOn(reg.pushManager, "subscribe").mockImplementation(() => new Promise((r) => (done = () => r(sub as never))));
    const add = vi.fn(() => Promise.resolve("dev1"));
    addDevice = add;
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(done).toBeTypeOf("function"));
    await releasePushForSignOut(); // reads no subscription yet: nothing to release
    done();
    expect(await p).toBe("cancelled");
    expect(add).not.toHaveBeenCalled();
    expect(unsubscribed).toBe(1);
    expect(localStorage.getItem("af-push-sub-id")).toBeNull();
  });
  it("a sign-out while the CP registers the device releases it again once the CP answers", async () => {
    let answer!: (id: string) => void;
    addDevice = () => new Promise((r) => (answer = r));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(answer).toBeTypeOf("function"));
    await releasePushForSignOut();
    released.length = 0;
    unsubscribed = 0;
    answer("dev1");
    expect(await p).toBe("cancelled");
    expect(released).toEqual([sub.toJSON()]);
    expect(unsubscribed).toBe(1);
    expect(localStorage.getItem("af-push-sub-id")).toBeNull();
  });
  it("a failed registration takes back only a subscription this call made", async () => {
    addDevice = () => Promise.reject(new Error("cap"));
    await expect(enablePush("AQAB")).rejects.toThrow("cap"); // reuses the existing subscription
    expect(unsubscribed).toBe(0);
    current = null;
    await expect(enablePush("AQAB")).rejects.toThrow("cap"); // made it itself
    expect(unsubscribed).toBe(1);
  });
  it("gives up with an error when the service worker never becomes ready", async () => {
    vi.useFakeTimers();
    Object.defineProperty(navigator, "serviceWorker", {
      value: { getRegistration: () => Promise.resolve(undefined), ready: new Promise(() => {}) },
      configurable: true,
    });
    const p = enablePush("AQAB");
    const failed = expect(p).rejects.toThrow("service worker not ready");
    await vi.advanceTimersByTimeAsync(10_000);
    await failed;
    expect(subscribed).toBe(0);
  });
  it("derives the CP's row id from the endpoint", async () => {
    const want = createHash("sha256").update("https://push.example/x").digest("hex").slice(0, 16);
    expect(await deviceIdFor({ endpoint: "https://push.example/x" } as PushSubscription)).toBe(want);
  });

  it("an enable pressed after the sign-out started registers nothing, even while the old release is still out", async () => {
    const api = await import("./pushApi.ts");
    let finish!: () => void;
    vi.spyOn(api, "releasePushEndpoint").mockImplementation(() => new Promise<void>((r) => (finish = r)));
    const out = releasePushForSignOut(5000); // the old subscription's release is held
    await vi.waitFor(() => expect(finish).toBeTypeOf("function"));
    unsubscribed = 0;
    current = null; // the old subscription is already gone
    expect(await enablePush("AQAB")).toBe("cancelled");
    expect(subscribed).toBe(0);
    finish();
    await out;
  });
  it("a key swap whose old release answers after the sign-out neither unsubscribes nor subscribes again", async () => {
    sub.options.applicationServerKey = keyBytes("AgAB");
    const api = await import("./pushApi.ts");
    let finish!: () => void;
    vi.spyOn(api, "releasePushEndpoint").mockImplementationOnce(() => new Promise<void>((r) => (finish = r)));
    localStorage.setItem("af-push-sub-id", "old");
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(finish).toBeTypeOf("function"));
    const out = releasePushForSignOut(5000);
    await vi.waitFor(() => expect(unsubscribed).toBe(1)); // the sign-out's own unsubscribe
    finish();
    expect(await p).toBe("cancelled");
    await out;
    expect(unsubscribed).toBe(1);
    expect(subscribed).toBe(0);
    expect(localStorage.getItem("af-push-sub-id")).toBe("old");
  });
  it("releases the CP row after a sign-out even when the registration's answer is lost", async () => {
    let fail!: (e: Error) => void;
    addDevice = () => new Promise((_, rej) => (fail = rej));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(fail).toBeTypeOf("function"));
    const out = releasePushForSignOut(50);
    await out;
    released.length = 0;
    fail(new Error("network")); // the CP may have committed the row
    expect(await p).toBe("cancelled");
    expect(released).toEqual([sub.toJSON()]);
  });
  it("the sign-out waits for a running enable to take its registration back", async () => {
    let answer!: (id: string) => void;
    addDevice = () => new Promise((r) => (answer = r));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(answer).toBeTypeOf("function"));
    let out = false;
    const done = releasePushForSignOut(5000).then(() => (out = true));
    await new Promise((r) => setTimeout(r, 30));
    expect(out).toBe(false); // the enable has not settled
    released.length = 0;
    answer("dev1");
    await done;
    expect(await p).toBe("cancelled");
    expect(released).toEqual([sub.toJSON()]);
  });
  it("reports cancelled, not a denial, when the sign-out comes while the permission prompt is open", async () => {
    let decide!: (v: string) => void;
    (window as any).Notification = { permission: "default", requestPermission: () => new Promise((r) => (decide = r)) };
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(decide).toBeTypeOf("function"));
    const t0 = Date.now();
    await releasePushForSignOut(); // nothing has been changed yet: it does not wait for the prompt
    expect(Date.now() - t0).toBeLessThan(500);
    const probeCalls = vi.fn(() => Promise.resolve("AQAB"));
    probe = probeCalls;
    decide("granted");
    expect(await p).toBe("cancelled");
    expect(probeCalls).not.toHaveBeenCalled(); // granted after the sign-out goes no further
    expect(subscribed).toBe(0);
  });
  it("a subscribe() that fails after the sign-out started reads as cancelled", async () => {
    current = null;
    let fail!: (e: Error) => void;
    const reg = (await navigator.serviceWorker.getRegistration())!;
    vi.spyOn(reg.pushManager, "subscribe").mockImplementation(() => new Promise((_, rej) => (fail = rej)));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(fail).toBeTypeOf("function"));
    await releasePushForSignOut();
    fail(new Error("push service down"));
    expect(await p).toBe("cancelled");
  });
  it("lets the person turn push on again on the same page after the sign-out was called off", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    await releasePushForSignOut(100); // e.g. the browser's "leave this page?" prompt was declined
    expect(await enablePush("AQAB")).toBe("cancelled");
    vi.setSystemTime(Date.now() + 6000);
    expect(await enablePush("AQAB")).toBe("ok");
  });
  it("releases the CP row when the sign-out reads nothing because the failed enable was already ending its subscription", async () => {
    current = null;
    let fail!: (e: Error) => void;
    addDevice = () => new Promise((_, rej) => (fail = rej));
    let finishUnsub!: () => void;
    const made = {
      ...sub,
      unsubscribe: () => {
        unsubscribed++;
        current = null; // the browser no longer lists it
        return new Promise<boolean>((r) => (finishUnsub = () => r(true)));
      },
    };
    const reg = (await navigator.serviceWorker.getRegistration())!;
    vi.spyOn(reg.pushManager, "subscribe").mockResolvedValue(made as never);
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(fail).toBeTypeOf("function"));
    fail(new Error("network")); // the CP may have committed the row; the answer is lost
    await vi.waitFor(() => expect(finishUnsub).toBeTypeOf("function"));
    await releasePushForSignOut(50); // reads null: nothing to release from its side
    expect(released).toEqual([]);
    finishUnsub();
    expect(await p).toBe("cancelled");
    expect(released).toEqual([sub.toJSON()]);
  });
  it("hands the screen the key an enable subscribed with", async () => {
    probe = () => Promise.resolve("AgAB");
    const seen: string[] = [];
    await enablePush("AQAB", (k) => seen.push(k));
    expect(seen).toEqual(["AgAB"]);
  });
  it("dropLocalSubscription does nothing without the endpoint it was told about", async () => {
    localStorage.setItem("af-push-sub-id", "dev1");
    await dropLocalSubscription("");
    expect(unsubscribed).toBe(0);
    expect(localStorage.getItem("af-push-sub-id")).toBe("dev1");
  });
  it("dropLocalSubscription leaves a subscription alone when it is not the one whose row was removed", async () => {
    Object.assign(sub, { endpoint: "https://push.example/x" });
    localStorage.setItem("af-push-sub-id", "dev1");
    await dropLocalSubscription("https://push.example/other"); // a different registration took its place
    expect(unsubscribed).toBe(0);
    expect(localStorage.getItem("af-push-sub-id")).toBe("dev1");
    await dropLocalSubscription("https://push.example/x");
    expect(unsubscribed).toBe(1);
    expect(localStorage.getItem("af-push-sub-id")).toBeNull();
  });
  it("asks for the permission before anything else, so it runs inside the tap", async () => {
    const order: string[] = [];
    (window as any).Notification = {
      permission: "default",
      requestPermission: () => (order.push("permission"), Promise.resolve("granted")),
    };
    probe = () => (order.push("key"), Promise.resolve("AQAB"));
    expect(await enablePush("AQAB")).toBe("ok");
    expect(order).toEqual(["permission", "key"]);
  });
  it("uses the screen's key when the key read does not answer in time", async () => {
    vi.useFakeTimers();
    current = null;
    probe = () => new Promise(() => {});
    const p = enablePush("AQAB");
    await vi.advanceTimersByTimeAsync(5000);
    expect(await p).toBe("ok");
    expect(subscribed).toBe(1);
  });
  it("dropLocalSubscription ends the browser side only and forgets the id", async () => {
    Object.assign(sub, { endpoint: "https://push.example/x" });
    localStorage.setItem("af-push-sub-id", "dev1");
    await dropLocalSubscription("https://push.example/x");
    expect(unsubscribed).toBe(1);
    expect(removed).toEqual([]);
    expect(released).toEqual([]);
    expect(localStorage.getItem("af-push-sub-id")).toBeNull();
  });
  it("falls back to the stored id when the endpoint cannot be hashed, and to none without one", async () => {
    vi.spyOn(crypto.subtle, "digest").mockRejectedValue(new Error("no subtle"));
    const s = { endpoint: "https://push.example/x" } as PushSubscription;
    expect(await deviceIdFor(s)).toBe("");
    localStorage.setItem("af-push-sub-id", "dev1");
    expect(await deviceIdFor(s)).toBe("dev1");
  });

  it("disable keeps an entry another tab wrote meanwhile, also one whose token was dropped", async () => {
    const written = JSON.stringify({ endpoint: "", token: "", v: "x" });
    localStorage.setItem("af-push-release-token", "before");
    localStorage.setItem("af-push-sub-id", "dev1");
    onRemove = () => localStorage.setItem("af-push-release-token", written);
    await disablePush();
    expect(removed).toEqual(["dev1"]);
    expect(localStorage.getItem("af-push-release-token")).toBe(written);
    expect(localStorage.getItem("af-push-sub-id")).toBe("dev1");
  });
  it("releases a cancelled registration with the binding of its own attempt, not the stored one", async () => {
    addBinding = { endpoint: "https://push.example/x", token: "mine" };
    let answer!: (id: string) => void;
    addDevice = () => new Promise((r) => (answer = r));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(answer).toBeTypeOf("function"));
    await releasePushForSignOut();
    releasedWith.length = 0;
    bindingNow = { endpoint: "https://push.example/x", token: "another-tabs" };
    localStorage.setItem("af-push-release-token", "another-tabs");
    localStorage.setItem("af-push-sub-id", "dev1");
    answer("dev1");
    expect(await p).toBe("cancelled");
    expect(releasedWith).toEqual([addBinding]);
    expect(localStorage.getItem("af-push-release-token")).toBe("another-tabs");
    expect(localStorage.getItem("af-push-sub-id")).toBe("dev1");
  });
  it("an answer that arrives after a sign-out is not stored, and the unchanged earlier binding is forgotten", async () => {
    bindingNow = { endpoint: "https://push.example/x", token: "before" };
    addBinding = { endpoint: "https://push.example/x", token: "late" };
    localStorage.setItem("af-push-release-token", "before");
    let answer!: (id: string) => void;
    addDevice = () => new Promise((r) => (answer = r));
    const set = vi.spyOn(Storage.prototype, "setItem");
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(answer).toBeTypeOf("function"));
    await releasePushForSignOut(50);
    answer("dev1");
    expect(await p).toBe("cancelled");
    expect(set).not.toHaveBeenCalled();
    expect(localStorage.getItem("af-push-release-token")).toBeNull();
  });
  it("a lost answer releases by the keys and leaves a binding written since the attempt started", async () => {
    bindingNow = { endpoint: "https://push.example/x", token: "before" };
    let fail!: (e: Error) => void;
    addDevice = () => new Promise((_, rej) => (fail = rej));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(fail).toBeTypeOf("function"));
    await releasePushForSignOut(50);
    releasedWith.length = 0;
    bindingNow = { endpoint: "https://push.example/x", token: "another-tabs" };
    localStorage.setItem("af-push-release-token", "another-tabs");
    fail(new Error("network"));
    expect(await p).toBe("cancelled");
    expect(releasedWith).toEqual([null]);
    expect(localStorage.getItem("af-push-release-token")).toBe("another-tabs");
  });
  it("a lost answer forgets a binding that has not changed since the attempt started", async () => {
    bindingNow = { endpoint: "https://push.example/x", token: "before" };
    localStorage.setItem("af-push-release-token", "before");
    let fail!: (e: Error) => void;
    addDevice = () => new Promise((_, rej) => (fail = rej));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(fail).toBeTypeOf("function"));
    await releasePushForSignOut(50);
    fail(new Error("network"));
    expect(await p).toBe("cancelled");
    expect(localStorage.getItem("af-push-release-token")).toBeNull();
  });
});

/** Every AbortSignal.timeout made from here on, to tell which request got which limit. */
function timeoutSignals() {
  const real = AbortSignal.timeout.bind(AbortSignal);
  const made = new Map<AbortSignal, number>();
  vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
    const s = real(ms);
    made.set(s, ms);
    return s;
  });
  return (s: AbortSignal | undefined) => s && made.get(s);
}

describe("web push requests sent from inside the turn are bounded", () => {
  const limits = () => {
    const of = timeoutSignals();
    return () => signals.map(of);
  };

  it("releasing the old row at a key swap", async () => {
    const got = limits();
    sub.options.applicationServerKey = keyBytes("AgAB");
    expect(await enablePush("AQAB")).toBe("ok");
    expect(got()).toEqual([10_000]);
  });
  it("turning push off, by id and by keys", async () => {
    const got = limits();
    localStorage.setItem("af-push-sub-id", "dev1");
    await disablePush();
    current = sub;
    await disablePush();
    expect(removed).toEqual(["dev1"]);
    expect(got()).toEqual([10_000, 10_000]);
  });
  it.each(["answered", "lost"])("taking back a registration whose answer was %s after a sign-out", async (how) => {
    const got = limits();
    let settle!: () => void;
    addDevice = () => new Promise((res, rej) => (settle = () => (how === "lost" ? rej(new Error("network")) : res("dev1"))));
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(settle).toBeTypeOf("function"));
    await releasePushForSignOut(20);
    signals.length = 0;
    settle();
    expect(await p).toBe("cancelled");
    expect(got()).toEqual([10_000]);
  });
  it("releasing after a sign-out that started while the failed enable ended its subscription", async () => {
    const got = limits();
    current = null;
    let finishUnsub!: () => void;
    addDevice = () => Promise.reject(new Error("network"));
    const reg = (await navigator.serviceWorker.getRegistration())!;
    vi.spyOn(reg.pushManager, "subscribe").mockResolvedValue({
      ...sub,
      unsubscribe: () => new Promise<boolean>((r) => (finishUnsub = () => r(true))),
    } as never);
    const p = enablePush("AQAB");
    await vi.waitFor(() => expect(finishUnsub).toBeTypeOf("function"));
    await releasePushForSignOut(20);
    finishUnsub();
    expect(await p).toBe("cancelled");
    expect(got()).toEqual([10_000]);
  });
});

/** The part of the Web Locks API the module uses: one holder at a time, a pending request can abort. */
function fakeLocks() {
  let tail: Promise<unknown> = Promise.resolve();
  return {
    request: (_name: string, opts: { signal?: AbortSignal }, fn: () => Promise<unknown>) =>
      new Promise((resolve, reject) => {
        let dropped = false;
        opts.signal?.addEventListener("abort", () => {
          dropped = true;
          reject(new DOMException("aborted", "AbortError"));
        });
        tail = tail.then(() => (dropped ? undefined : fn().then(resolve, reject)));
      }),
  };
}

describe("web push across tabs", () => {
  // A second copy of the module is a second tab: its own sign-out state, the same storage and locks.
  const otherTab = async (): Promise<WebPush> => {
    vi.resetModules();
    return import("./webPush.ts");
  };
  beforeEach(() => Object.defineProperty(navigator, "locks", { value: fakeLocks(), configurable: true }));

  it("registers one tab at a time, so answers cannot arrive out of order", async () => {
    const answers: ((id: string) => void)[] = [];
    addDevice = () => new Promise((r) => answers.push(r));
    const first = enablePush("AQAB");
    await vi.waitFor(() => expect(answers).toHaveLength(1));
    const second = (await otherTab()).enablePush("AQAB");
    await new Promise((r) => setTimeout(r, 30));
    expect(answers).toHaveLength(1);
    answers[0]!("dev1");
    expect(await first).toBe("ok");
    await vi.waitFor(() => expect(answers).toHaveLength(2));
    answers[1]!("dev1");
    expect(await second).toBe("ok");
  });

  it("lets another tab register only after a cancelled attempt is taken back, with a new subscription", async () => {
    const reg = (await navigator.serviceWorker.getRegistration())!;
    vi.spyOn(sub, "unsubscribe").mockImplementation(() => {
      current = null;
      return Promise.resolve(true);
    });
    const subscribe = vi.spyOn(reg.pushManager, "subscribe");
    let fail!: (e: Error) => void;
    addDevice = () => new Promise((_, rej) => (fail = rej));
    const first = enablePush("AQAB");
    await vi.waitFor(() => expect(fail).toBeTypeOf("function"));
    const tabB = await otherTab();
    await releasePushForSignOut(20);
    const add = vi.fn(() => {
      expect(released.length).toBeGreaterThan(1); // the sign-out's release and the take-back
      return Promise.resolve("dev2");
    });
    const failFirst = fail;
    addDevice = add;
    const second = tabB.enablePush("AQAB");
    await new Promise((r) => setTimeout(r, 30));
    expect(add).not.toHaveBeenCalled();
    failFirst(new Error("network"));
    expect(await first).toBe("cancelled");
    expect(await second).toBe("ok");
    expect(add).toHaveBeenCalledTimes(1);
    expect(subscribe).toHaveBeenCalledTimes(1);
  });

  it("turns push off only after an enable running in another tab has finished", async () => {
    let answer!: (id: string) => void;
    addDevice = () => new Promise((r) => (answer = r));
    const on = enablePush("AQAB");
    await vi.waitFor(() => expect(answer).toBeTypeOf("function"));
    const off = (await otherTab()).disablePush();
    await new Promise((r) => setTimeout(r, 30));
    expect(unsubscribed).toBe(0);
    answer("dev1");
    expect(await on).toBe("ok");
    await off;
    expect(removed).toEqual(["dev1"]);
    expect(unsubscribed).toBe(1);
    expect(localStorage.getItem("af-push-sub-id")).toBeNull();
  });

  it("does not wait for ever on a tab that never lets go", async () => {
    vi.useFakeTimers();
    let calls = 0;
    addDevice = () => (++calls === 1 ? new Promise<string>(() => {}) : Promise.resolve("dev2"));
    void enablePush("AQAB");
    await vi.advanceTimersByTimeAsync(0);
    expect(calls).toBe(1);
    const second = (await otherTab()).enablePush("AQAB");
    await vi.advanceTimersByTimeAsync(59_000);
    expect(calls).toBe(1);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(await second).toBe("ok");
  });

  it("an enable still waiting for its turn is dropped by a sign-out, which does not wait for it", async () => {
    let answer!: (id: string) => void;
    const add = vi.fn(() => new Promise<string>((r) => (answer = r)));
    addDevice = add;
    const other = await otherTab();
    const holder = other.enablePush("AQAB");
    await vi.waitFor(() => expect(add).toHaveBeenCalledTimes(1));
    const reg = (await navigator.serviceWorker.getRegistration())!;
    const read = vi.spyOn(reg.pushManager, "getSubscription");
    const waiting = enablePush("AQAB");
    await new Promise((r) => setTimeout(r, 30));
    expect(read).not.toHaveBeenCalled();
    const t0 = Date.now();
    await releasePushForSignOut(5000);
    expect(Date.now() - t0).toBeLessThan(1500);
    read.mockClear(); // the sign-out's own read
    answer("dev1");
    expect(await holder).toBe("ok");
    expect(await waiting).toBe("cancelled");
    expect(read).not.toHaveBeenCalled();
    expect(add).toHaveBeenCalledTimes(1);
  });

  it("passes on a failure from inside the turn instead of running the enable twice", async () => {
    const add = vi.fn(() => Promise.reject(new DOMException("timed out", "TimeoutError")));
    addDevice = add;
    await expect(enablePush("AQAB")).rejects.toThrow("timed out");
    expect(add).toHaveBeenCalledTimes(1);
  });
});
